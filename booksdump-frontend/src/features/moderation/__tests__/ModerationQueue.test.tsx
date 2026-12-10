import React from 'react';
import { act, render, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { MemoryRouter, Route, Routes, useLocation } from 'react-router';

import i18n from '@/app/i18n';
import ModerationQueue from '@/features/moderation/ModerationQueue';
import * as moderationApi from '@/api/moderation';
import { moderationUpload } from '@/features/moderation/__tests__/fixtures';

vi.mock('@/api/moderation', async (importOriginal) => {
    const actual = await importOriginal<typeof import('@/api/moderation')>();
    return { ...actual, listModerationUploads: vi.fn() };
});

vi.mock('@/context/AuthContext', () => ({ useAuth: () => ({ user: { username: 'oladio' } }) }));
const access = vi.hoisted(() => ({ notePending: vi.fn() }));
vi.mock('@/features/uploads/uploadsAccess', () => access);

const api = vi.mocked(moderationApi);

const Where: React.FC = () => {
    const location = useLocation();
    return <div data-testid="where">{location.pathname + location.search}</div>;
};

const renderQueue = (entry = '/moderation/uploads') =>
    render(
        <MemoryRouter initialEntries={[entry]}>
            <Routes>
                <Route path="/moderation/uploads" element={<ModerationQueue />} />
                <Route path="/moderation/uploads/:id" element={<div>detail</div>} />
            </Routes>
            <Where />
        </MemoryRouter>,
    );

describe('ModerationQueue', () => {
    beforeAll(() => {
        // Radix Select asks the DOM for pointer capture and scrolling, which
        // jsdom does not implement; the catalogue's tests shim them alike.
        Element.prototype.hasPointerCapture ??= () => false;
        Element.prototype.releasePointerCapture ??= () => undefined;
        Element.prototype.scrollIntoView ??= () => undefined;
    });

    beforeEach(async () => {
        vi.clearAllMocks();
        await act(() => i18n.changeLanguage('ru'));
    });

    it('asks for the pending uploads first and lists title, authors, uploader and age', async () => {
        api.listModerationUploads.mockResolvedValue({
            uploads: [moderationUpload()],
            has_more: false,
        });
        renderQueue();

        const row = await screen.findByRole('link', { name: /Стихи разных лет/ });
        expect(api.listModerationUploads).toHaveBeenCalledWith(
            'pending',
            1,
            expect.any(AbortSignal),
        );
        expect(within(row).getByText('Николай Глазков')).toBeInTheDocument();
        expect(within(row).getByText(/irina_k/)).toBeInTheDocument();
        expect(within(row).getByText(/2 часа назад/)).toBeInTheDocument();
        expect(row).toHaveAttribute(
            'href',
            '/moderation/uploads/6f1c2b1e-0000-4000-8000-000000000001',
        );
    });

    it('gives the badges the queue length it shows, from the pending first page only', async () => {
        api.listModerationUploads.mockResolvedValue({
            uploads: [moderationUpload()],
            has_more: true,
        });
        const { unmount } = renderQueue();
        await screen.findByRole('link', { name: /Стихи разных лет/ });
        expect(access.notePending).toHaveBeenCalledWith('oladio', 1, true);
        unmount();

        access.notePending.mockClear();
        renderQueue('/moderation/uploads?status=rejected');
        await screen.findByRole('link', { name: /Стихи разных лет/ });
        expect(access.notePending).not.toHaveBeenCalled();
    });

    it('says the account is gone when the uploader is null', async () => {
        api.listModerationUploads.mockResolvedValue({
            uploads: [moderationUpload({ uploader: null })],
            has_more: false,
        });
        renderQueue();
        expect(await screen.findByText(/аккаунт удалён/)).toBeInTheDocument();

        await act(() => i18n.changeLanguage('en'));
        expect(await screen.findByText(/account deleted/)).toBeInTheDocument();
    });

    it('shows metadata as text, never as markup', async () => {
        const hostile = '<img src=x onerror=alert(1)>';
        api.listModerationUploads.mockResolvedValue({
            uploads: [
                moderationUpload({
                    meta: { title: hostile, authors: [{ last: '<b>bold</b>' }] },
                    uploader: { id: 3, username: '<i>u</i>' },
                }),
            ],
            has_more: false,
        });
        const { container } = renderQueue();
        expect(await screen.findByText(hostile)).toBeInTheDocument();
        expect(screen.getByText('<b>bold</b>')).toBeInTheDocument();
        expect(container.querySelector('img, b, i')).toBeNull();
    });

    it('filters by another status through the address', async () => {
        api.listModerationUploads.mockResolvedValue({ uploads: [], has_more: false });
        renderQueue();
        expect(await screen.findByText('Ничего не ждёт решения.')).toBeInTheDocument();

        await userEvent.click(screen.getByRole('combobox', { name: 'Статус' }));
        await userEvent.click(await screen.findByRole('option', { name: 'Не опубликовалось' }));

        await waitFor(() =>
            expect(api.listModerationUploads).toHaveBeenLastCalledWith(
                'approval_failed',
                1,
                expect.any(AbortSignal),
            ),
        );
        expect(screen.getByTestId('where')).toHaveTextContent(
            '/moderation/uploads?status=approval_failed',
        );
        expect(await screen.findByText('Здесь пусто.')).toBeInTheDocument();
    });

    it('loads the next page on request', async () => {
        api.listModerationUploads
            .mockResolvedValueOnce({ uploads: [moderationUpload()], has_more: true })
            .mockResolvedValueOnce({
                uploads: [moderationUpload({ id: 'second', meta: { title: 'Вторая' } })],
                has_more: false,
            });
        renderQueue();
        await userEvent.click(await screen.findByRole('button', { name: 'Показать ещё' }));
        expect(await screen.findByRole('link', { name: /Вторая/ })).toBeInTheDocument();
        expect(api.listModerationUploads).toHaveBeenLastCalledWith(
            'pending',
            2,
            expect.any(AbortSignal),
        );
        expect(screen.getByRole('link', { name: /Стихи разных лет/ })).toBeInTheDocument();
        expect(screen.queryByRole('button', { name: 'Показать ещё' })).toBeNull();
    });
});
