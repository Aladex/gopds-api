import React from 'react';
import { act, fireEvent, render, screen, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { MemoryRouter, Route, Routes } from 'react-router';

import i18n from '@/app/i18n';
import UploadsPage from '@/features/uploads/UploadsPage';
import * as uploadsApi from '@/api/uploads';
import { ownUpload } from '@/features/uploads/__tests__/fixtures';
import { ApiError } from '@/api/errors';

vi.mock('@/api/uploads', async (importOriginal) => {
    const actual = await importOriginal<typeof import('@/api/uploads')>();
    return {
        ...actual,
        listUploads: vi.fn(),
        getUpload: vi.fn(),
        uploadFile: vi.fn(),
        sendUpload: vi.fn(),
        withdrawUpload: vi.fn(),
        sendUploadToKindle: vi.fn(),
    };
});

const access = vi.hoisted(() => ({
    markUploadsSeen: vi.fn(),
    refreshUploadsAccess: vi.fn(),
    closeUploadsAccess: vi.fn(),
    state: { account: 'irina_k', available: true as boolean | undefined, changed: false },
}));
vi.mock('@/features/uploads/uploadsAccess', () => ({
    useUploadsAccess: () => access.state,
    markUploadsSeen: access.markUploadsSeen,
    refreshUploadsAccess: access.refreshUploadsAccess,
    closeUploadsAccess: access.closeUploadsAccess,
}));
// Requests closed: the page is the uploads' alone.
vi.mock('@/features/requests/useRequestsAvailable', () => ({
    useRequestsAvailable: () => ({ available: false, known: true }),
}));
vi.mock('@/context/AuthContext', () => ({
    useAuth: () => ({ user: { username: 'irina_k', is_moderator: false } }),
}));
vi.mock('@/context/SearchBarContext', () => ({
    useSearchBar: () => ({ languages: ['ru', 'en'] }),
}));
vi.mock('@/features/catalogue/BookPreviewDialog', () => ({
    default: ({ open }: { open: boolean }) =>
        open ? <div role="dialog" aria-label="reader" /> : null,
}));
vi.mock('sonner', () => ({ toast: { success: vi.fn(), error: vi.fn(), info: vi.fn() } }));

const api = vi.mocked(uploadsApi);

const renderPage = () =>
    render(
        <MemoryRouter initialEntries={['/uploads']}>
            <Routes>
                <Route path="/uploads" element={<UploadsPage />} />
                <Route path="/404" element={<div>not found</div>} />
            </Routes>
        </MemoryRouter>,
    );

const rowOf = (title: string) =>
    screen.getByRole('heading', { name: title }).closest('li') as HTMLElement;

describe('UploadsPage', () => {
    beforeEach(async () => {
        vi.clearAllMocks();
        access.state = { account: 'irina_k', available: true, changed: false };
        await act(() => i18n.changeLanguage('ru'));
    });

    afterEach(() => {
        vi.useRealTimers();
    });

    it('lists the uploads with what each one allows, and marks them seen', async () => {
        const uploads = [
            ownUpload({ id: 'd', meta: { title: 'Сказки народов Севера', authors: [] } }),
            ownUpload({
                id: 'p',
                status: 'pending',
                can_edit: false,
                meta: { title: 'Стихи разных лет' },
            }),
            ownUpload({
                id: 'r',
                status: 'rejected',
                can_read: false,
                can_edit: false,
                can_withdraw: false,
                reason: 'Этот перевод уже есть в библиотеке.',
                meta: { title: 'Племянник чародея' },
            }),
        ];
        api.listUploads.mockResolvedValue({ uploads, has_more: false });
        renderPage();

        const draft = within(
            await screen
                .findByRole('heading', { name: 'Сказки народов Севера' })
                .then(() => rowOf('Сказки народов Севера')),
        );
        expect(draft.getByText('Автор не указан')).toBeInTheDocument();
        expect(draft.getByText('Черновик')).toBeInTheDocument();
        expect(draft.getByRole('button', { name: 'Продолжить' })).toBeInTheDocument();
        expect(draft.getByRole('button', { name: 'Отозвать' })).toBeInTheDocument();

        const pending = within(rowOf('Стихи разных лет'));
        expect(pending.getByText('На проверке')).toBeInTheDocument();
        expect(pending.getByText('пока видите только вы')).toBeInTheDocument();
        expect(pending.getByRole('button', { name: 'Читать' })).toBeInTheDocument();
        expect(pending.getByRole('button', { name: 'Скачать' })).toBeInTheDocument();

        const rejected = within(rowOf('Племянник чародея'));
        expect(rejected.getByText('Этот перевод уже есть в библиотеке.')).toBeInTheDocument();
        expect(rejected.queryByRole('button', { name: 'Читать' })).toBeNull();

        expect(access.markUploadsSeen).toHaveBeenCalledWith('irina_k', uploads);
    });

    it('after «more», asks about the uploads still being parsed by id and settles them in place', async () => {
        const errors = vi.spyOn(console, 'error').mockImplementation(() => {});
        const working = (id: string, title: string) =>
            ownUpload({
                id,
                status: 'processing',
                meta: { title, authors: [] },
                can_read: false,
                can_edit: false,
            });
        api.listUploads.mockImplementation(async (page = 1) =>
            page === 1
                ? { uploads: [working('a', 'Первая'), working('b', 'Вторая')], has_more: true }
                : {
                      uploads: [
                          ownUpload({ id: 'older', status: 'approved', meta: { title: 'Старая' } }),
                      ],
                      has_more: false,
                  },
        );
        let askedA = 0;
        api.getUpload.mockImplementation(async (id: string) => {
            if (id === 'a') {
                askedA += 1;
                return askedA < 3
                    ? working('a', 'Первая')
                    : ownUpload({ id: 'a', meta: { title: 'Первая' } });
            }
            return ownUpload({
                id: 'b',
                status: 'failed',
                error_class: 'drm',
                meta: { title: 'Вторая' },
                can_read: false,
                can_edit: false,
            });
        });
        // The first page already starts the poll, so the clock is fake from
        // the start, and the page is waited on by moving it, not by findBy.
        vi.useFakeTimers({ toFake: ['setTimeout', 'clearTimeout'] });
        try {
            renderPage();
            await act(() => vi.advanceTimersByTimeAsync(0));
            fireEvent.click(screen.getByRole('button', { name: 'Показать ещё' }));
            await act(() => vi.advanceTimersByTimeAsync(0));
            expect(screen.getByRole('heading', { name: 'Старая' })).toBeInTheDocument();
            expect(api.getUpload).not.toHaveBeenCalled();

            await act(() => vi.advanceTimersByTimeAsync(3000));
            expect(api.getUpload.mock.calls.map((call) => call[0]).sort()).toEqual(['a', 'b']);
            expect(
                within(rowOf('Вторая')).getByText('Книга защищена DRM, такую мы принять не можем.'),
            ).toBeInTheDocument();

            // An answer that changes nothing still asks again.
            await act(() => vi.advanceTimersByTimeAsync(3000));
            expect(api.getUpload.mock.calls.map((call) => call[0]).sort()).toEqual(['a', 'a', 'b']);
            await act(() => vi.advanceTimersByTimeAsync(3000));
            expect(api.getUpload.mock.calls.map((call) => call[0]).sort()).toEqual([
                'a',
                'a',
                'a',
                'b',
            ]);
            expect(
                within(rowOf('Первая')).getByRole('button', { name: 'Продолжить' }),
            ).toBeInTheDocument();

            await act(() => vi.advanceTimersByTimeAsync(15000));
            expect(api.getUpload).toHaveBeenCalledTimes(4);
            expect(vi.getTimerCount()).toBe(0);
        } finally {
            vi.useRealTimers();
        }
        // A poll is not another page: the list was read once per page.
        expect(api.listUploads.mock.calls.map((call) => call[0] ?? 1)).toEqual([1, 2]);
        expect(screen.getAllByRole('heading', { level: 3 })).toHaveLength(3);
        expect(errors.mock.calls.flat().join(' ')).not.toMatch(/same key/);
        errors.mockRestore();
    });

    it('does not skip page two when «Показать ещё» is clicked again before its answer', async () => {
        const first = Array.from({ length: 20 }, (_, i) =>
            ownUpload({ id: `up-${i}`, status: 'approved', meta: { title: `Upload ${i}` } }),
        );
        api.listUploads.mockImplementation((page = 1) =>
            page === 1
                ? Promise.resolve({ uploads: first, has_more: true })
                : new Promise(() => {}),
        );
        renderPage();
        await screen.findByText('Upload 0');
        await userEvent.dblClick(screen.getByRole('button', { name: 'Показать ещё' }));
        expect(api.listUploads.mock.calls.map((call) => call[0] ?? 1)).toEqual([1, 2]);
    });

    it('hides read and download on a withdrawn upload, even if the server still says readable', async () => {
        api.listUploads.mockResolvedValue({
            uploads: [
                ownUpload({
                    status: 'withdrawn',
                    can_read: true,
                    can_edit: false,
                    can_withdraw: false,
                }),
            ],
            has_more: false,
        });
        renderPage();
        const row = within(
            rowOf(
                await screen
                    .findByRole('heading', { name: 'Стихи разных лет' })
                    .then(() => 'Стихи разных лет'),
            ),
        );
        expect(row.getByText('Отозвано')).toBeInTheDocument();
        expect(row.queryByRole('button', { name: 'Читать' })).toBeNull();
        expect(row.queryByRole('button', { name: 'Скачать' })).toBeNull();
    });

    it('withdraws after asking, and the row loses read and download', async () => {
        api.listUploads.mockResolvedValue({
            uploads: [ownUpload({ status: 'pending', can_edit: false })],
            has_more: false,
        });
        api.withdrawUpload.mockResolvedValue(
            ownUpload({
                status: 'withdrawn',
                can_read: true,
                can_edit: false,
                can_withdraw: false,
            }),
        );
        renderPage();
        await screen.findByRole('heading', { name: 'Стихи разных лет' });

        await userEvent.click(
            within(rowOf('Стихи разных лет')).getByRole('button', { name: 'Отозвать' }),
        );
        const confirm = await screen.findByRole('dialog', { name: 'Отозвать загрузку?' });
        await userEvent.click(within(confirm).getByRole('button', { name: 'Отозвать' }));

        expect(api.withdrawUpload).toHaveBeenCalledWith('0b7d2c1e-0000-4000-8000-00000000000a');
        const row = within(rowOf('Стихи разных лет'));
        expect(await row.findByText('Отозвано')).toBeInTheDocument();
        expect(row.queryByRole('button', { name: 'Читать' })).toBeNull();
    });

    it('shows nothing of itself while uploads are closed to this reader', async () => {
        access.state = { account: 'irina_k', available: false, changed: false };
        api.listUploads.mockResolvedValue({ uploads: [], has_more: false });
        renderPage();
        expect(await screen.findByText('not found')).toBeInTheDocument();
    });

    it('closes the uploads everywhere once the list itself answers 404', async () => {
        api.listUploads.mockRejectedValue(new ApiError('not_found', 404));
        renderPage();
        expect(await screen.findByText('not found')).toBeInTheDocument();
        expect(access.closeUploadsAccess).toHaveBeenCalledWith('irina_k');
    });

    it('keeps the entry points through a list that failed for another reason', async () => {
        api.listUploads.mockRejectedValue(new ApiError('boom', 500));
        renderPage();
        await act(async () => {});
        expect(access.closeUploadsAccess).not.toHaveBeenCalled();
    });

    describe('the upload sheet', () => {
        const file = () =>
            new File(['<FictionBook/>'], 'glazkov-stihi.fb2', { type: 'application/octet-stream' });

        const pickFile = async (user: ReturnType<typeof userEvent.setup>) => {
            await user.click(await screen.findByRole('button', { name: 'Загрузить книгу' }));
            const sheet = await screen.findByRole('dialog', { name: 'Загрузить книгу' });
            await user.upload(within(sheet).getByLabelText('Выбрать файл'), file());
            return sheet;
        };

        /** Lets the answers already given land, without moving the clock. */
        const settle = () => act(() => vi.advanceTimersByTimeAsync(0));

        /**
         * The polling tests run on a fake clock, which the library's own
         * findBy waits would stall on: the page is drawn on the real one,
         * and the clock is faked from the press of the upload button on.
         */
        const pickFileOnFakeClock = async () => {
            const button = await screen.findByRole('button', { name: 'Загрузить книгу' });
            vi.useFakeTimers({ toFake: ['setTimeout', 'clearTimeout'] });
            // Plain events here: user-event's presses end on a zero timeout
            // that the testing library only moves on a jest clock, so on a
            // vitest one they never return.
            fireEvent.click(button);
            await settle();
            const sheet = screen.getByRole('dialog', { name: 'Загрузить книгу' });
            fireEvent.change(within(sheet).getByLabelText('Выбрать файл'), {
                target: { files: [file()] },
            });
            await settle();
            return sheet;
        };

        beforeEach(() => {
            api.listUploads.mockResolvedValue({ uploads: [], has_more: false });
        });

        it('stops the file on its way up when the page goes away, as a logout takes it', async () => {
            let signal: AbortSignal | undefined;
            api.uploadFile.mockImplementation((_file, _progress, given) => {
                signal = given;
                return new Promise(() => undefined);
            });
            const user = userEvent.setup();
            const page = renderPage();
            await pickFile(user);
            await vi.waitFor(() => expect(signal).toBeDefined());
            expect(signal!.aborted).toBe(false);

            page.unmount();
            expect(signal!.aborted).toBe(true);
        });

        it('polls every 3 s while the file is parsed and stops at the draft', async () => {
            api.uploadFile.mockResolvedValue({ result: 'accepted', id: 'new' });
            api.getUpload
                .mockResolvedValueOnce(ownUpload({ id: 'new', status: 'processing', meta: null }))
                .mockResolvedValueOnce(ownUpload({ id: 'new', status: 'processing', meta: null }))
                .mockResolvedValue(ownUpload({ id: 'new' }));
            renderPage();
            const sheet = await pickFileOnFakeClock();

            expect(within(sheet).getByText('Разбираем файл')).toBeInTheDocument();
            expect(api.getUpload).toHaveBeenCalledTimes(1);

            await act(() => vi.advanceTimersByTimeAsync(2900));
            expect(api.getUpload).toHaveBeenCalledTimes(1);
            await act(() => vi.advanceTimersByTimeAsync(100));
            expect(api.getUpload).toHaveBeenCalledTimes(2);
            await act(() => vi.advanceTimersByTimeAsync(3000));
            expect(api.getUpload).toHaveBeenCalledTimes(3);

            await settle();
            expect(within(sheet).getByLabelText('Название')).toHaveValue('Стихи разных лет');
            await act(() => vi.advanceTimersByTimeAsync(15000));
            expect(api.getUpload).toHaveBeenCalledTimes(3);
        });

        it('stops polling at a failure and names its class', async () => {
            api.uploadFile.mockResolvedValue({ result: 'accepted', id: 'new' });
            api.getUpload
                .mockResolvedValueOnce(ownUpload({ id: 'new', status: 'processing', meta: null }))
                .mockResolvedValue(
                    ownUpload({
                        id: 'new',
                        status: 'failed',
                        error_class: 'drm',
                        meta: null,
                        can_read: false,
                    }),
                );
            renderPage();
            const sheet = await pickFileOnFakeClock();

            await act(() => vi.advanceTimersByTimeAsync(3000));
            await settle();
            expect(
                within(sheet).getByText('Книга защищена DRM, такую мы принять не можем.'),
            ).toBeInTheDocument();
            await act(() => vi.advanceTimersByTimeAsync(15000));
            expect(api.getUpload).toHaveBeenCalledTimes(2);
        });

        it('links the catalogue book when the file is already there', async () => {
            const user = userEvent.setup();
            api.uploadFile.mockResolvedValue({ result: 'exists', bookId: 42 });
            renderPage();
            const sheet = await pickFile(user);

            expect(
                await within(sheet).findByText('Эта книга уже есть в библиотеке.'),
            ).toBeInTheDocument();
            expect(within(sheet).getByRole('link', { name: 'Открыть её' })).toHaveAttribute(
                'href',
                '/books/page/1?book_id=42',
            );
            expect(api.getUpload).not.toHaveBeenCalled();
        });

        it('says the reader uploaded this file before', async () => {
            const user = userEvent.setup();
            api.uploadFile.mockResolvedValue({ result: 'exists_upload', id: 'old' });
            renderPage();
            const sheet = await pickFile(user);
            expect(
                await within(sheet).findByText(
                    'Вы уже загружали этот файл. Он в списке ваших загрузок.',
                ),
            ).toBeInTheDocument();
        });

        it('names a refusal by its class', async () => {
            const user = userEvent.setup();
            api.uploadFile.mockResolvedValue({ result: 'refused', errorClass: 'quota_daily' });
            renderPage();
            const sheet = await pickFile(user);
            expect(
                await within(sheet).findByText(
                    'На сегодня загрузок хватит: не больше 20 в день. Попробуйте завтра.',
                ),
            ).toBeInTheDocument();
            expect(
                within(sheet).getByRole('button', { name: 'Выбрать другой файл' }),
            ).toBeInTheDocument();
        });
    });
});
