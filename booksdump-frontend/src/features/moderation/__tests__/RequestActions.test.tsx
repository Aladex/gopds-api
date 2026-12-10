import React from 'react';
import { act, render, screen, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { MemoryRouter } from 'react-router';

import i18n from '@/app/i18n';
import * as moderationApi from '@/api/moderationRequests';
import * as requestsApi from '@/api/requests';
import * as booksApi from '@/api/books';
import type { PublicRequest } from '@/api/requests';
import { useModeratorItems } from '@/features/moderation/RequestActions';
import RequestRow from '@/features/requests/RequestRow';
import { daysAgo, moderationRequest, publicRequest } from '@/features/requests/__tests__/fixtures';

vi.mock('@/api/moderationRequests', async (importOriginal) => ({
    ...(await importOriginal<typeof import('@/api/moderationRequests')>()),
    actOnRequest: vi.fn(),
}));
vi.mock('@/api/requests', async (importOriginal) => ({
    ...(await importOriginal<typeof import('@/api/requests')>()),
    lookup: vi.fn(),
}));
vi.mock('@/api/books', async (importOriginal) => ({
    ...(await importOriginal<typeof import('@/api/books')>()),
    listBooks: vi.fn(),
}));
const auth = vi.hoisted(() => ({
    user: { username: 'oladio', is_moderator: true } as Record<string, unknown>,
}));
vi.mock('@/context/AuthContext', () => ({ useAuth: () => ({ user: auth.user }) }));
vi.mock('@/features/requests/useRequestsAvailable', () => ({ refreshRequestsAccess: vi.fn() }));
vi.mock('sonner', () => ({ toast: { success: vi.fn(), error: vi.fn() } }));

const api = vi.mocked(moderationApi);
const requests = vi.mocked(requestsApi);
const books = vi.mocked(booksApi);

/** A public row as the list draws it for whoever is signed in. */
const Row: React.FC<{ request: PublicRequest; onDecided: () => void }> = ({
    request,
    onDecided,
}) => {
    const { items, forms } = useModeratorItems(request, onDecided);
    return (
        <ul>
            <RequestRow
                request={request}
                canUpload={false}
                onChange={() => {}}
                moderatorItems={items}
            />
            {forms}
        </ul>
    );
};

const renderRow = (request = publicRequest(), onDecided = vi.fn()) => {
    render(
        <MemoryRouter>
            <Row request={request} onDecided={onDecided} />
        </MemoryRouter>,
    );
    return onDecided;
};

const openMenu = async () => {
    await userEvent.click(screen.getByRole('button', { name: 'Ещё' }));
    return screen.findAllByRole('menuitem');
};

describe('useModeratorItems', () => {
    beforeEach(async () => {
        vi.clearAllMocks();
        auth.user = { username: 'oladio', is_moderator: true };
        await act(() => i18n.changeLanguage('ru'));
    });

    it('adds the moderators’ items under the reader’s, and none for a reader', async () => {
        renderRow();
        expect((await openMenu()).map((item) => item.textContent)).toEqual([
            'Пожаловаться',
            'Уже есть в библиотеке',
            'Объединить с другой',
            'Убрать из списка',
        ]);
    });

    it('gives a reader only the complaint', async () => {
        auth.user = { username: 'reader', is_moderator: false };
        renderRow();
        expect((await openMenu()).map((item) => item.textContent)).toEqual(['Пожаловаться']);
    });

    it('links a catalogue book after showing which book the number is', async () => {
        books.listBooks.mockResolvedValue({
            books: [
                {
                    id: 321,
                    title: 'Оккульттрегер',
                    authors: [{ id: 1, full_name: 'Алексей Сальников' }],
                    registerdate: daysAgo(4),
                } as never,
            ],
            length: 1,
        });
        api.actOnRequest.mockResolvedValue(moderationRequest({ status: 'appeared' }));
        const onDecided = renderRow();
        await openMenu();
        await userEvent.click(screen.getByRole('menuitem', { name: 'Уже есть в библиотеке' }));

        const sheet = await screen.findByRole('dialog', { name: 'Уже есть в библиотеке' });
        const link = within(sheet).getByRole('button', { name: 'Привязать' });
        expect(link).toBeDisabled();
        await userEvent.type(
            within(sheet).getByLabelText('Номер книги в каталоге'),
            '/books/book/321',
        );
        expect(
            await within(sheet).findByText(/Книга «Оккульттрегер», Алексей Сальников/),
        ).toBeInTheDocument();
        expect(books.listBooks).toHaveBeenLastCalledWith(expect.objectContaining({ book_id: 321 }));
        expect(within(sheet).getByText(/Решение подпишется: oladio\./)).toBeInTheDocument();
        await userEvent.click(link);
        expect(api.actOnRequest).toHaveBeenCalledWith(publicRequest().id, {
            action: 'link',
            book_id: 321,
            source: 'catalog',
        });
        expect(onDecided).toHaveBeenCalled();
    });

    it('links nothing while the number names no visible book', async () => {
        books.listBooks.mockResolvedValue({ books: [], length: 0 });
        renderRow();
        await openMenu();
        await userEvent.click(screen.getByRole('menuitem', { name: 'Уже есть в библиотеке' }));
        const sheet = await screen.findByRole('dialog', { name: 'Уже есть в библиотеке' });
        await userEvent.type(within(sheet).getByLabelText('Номер книги в каталоге'), '999');
        expect(
            await within(sheet).findByText('Такой книги в каталоге не видно.'),
        ).toBeInTheDocument();
        expect(within(sheet).getByRole('button', { name: 'Привязать' })).toBeDisabled();
        expect(api.actOnRequest).not.toHaveBeenCalled();
    });

    it('merges into another open request found by its words, never into itself', async () => {
        requests.lookup.mockResolvedValue({
            items: [
                publicRequest(),
                publicRequest({ id: 'other', title: 'Оккульттрегер (роман)', voters: 3 }),
            ],
        });
        api.actOnRequest.mockResolvedValue(moderationRequest({ status: 'merged' }));
        renderRow();
        await openMenu();
        await userEvent.click(screen.getByRole('menuitem', { name: 'Объединить с другой' }));
        const sheet = await screen.findByRole('dialog', { name: 'Объединить с другой заявкой' });
        await userEvent.type(within(sheet).getByLabelText('Найти заявку'), 'оккульт');
        const into = await within(sheet).findAllByRole('button', { name: 'Объединить с этой' });
        expect(into).toHaveLength(1);
        await userEvent.click(into[0]);
        expect(api.actOnRequest).toHaveBeenCalledWith(publicRequest().id, {
            action: 'merge',
            into: 'other',
        });
    });
});
