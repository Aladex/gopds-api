import React from 'react';
import { act, fireEvent, render, screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { MemoryRouter, Route, Routes } from 'react-router';

import i18n from '@/app/i18n';
import ModerationDetail from '@/features/moderation/ModerationDetail';
import * as moderationApi from '@/api/moderation';
import { ApiError } from '@/api/errors';
import { moderationUpload } from '@/features/moderation/__tests__/fixtures';

vi.mock('@/api/moderation', async (importOriginal) => {
    const actual = await importOriginal<typeof import('@/api/moderation')>();
    return { ...actual, getModerationUpload: vi.fn(), decideUpload: vi.fn() };
});

vi.mock('@/context/AuthContext', () => ({
    useAuth: () => ({ user: { username: 'oladio', is_moderator: true, is_superuser: true } }),
}));

// The reader is a heavy component of its own; what matters here is which
// book it is asked to open and through which client.
const reader = vi.hoisted(() => ({ props: null as null | Record<string, unknown> }));
vi.mock('@/features/catalogue/BookPreviewDialog', () => ({
    default: (props: Record<string, unknown>) => {
        reader.props = props;
        return props.open ? <div role="dialog" aria-label="reader" /> : null;
    },
}));

import * as uploadsAccess from '@/features/uploads/uploadsAccess';

vi.mock('sonner', () => ({ toast: { success: vi.fn(), error: vi.fn(), info: vi.fn() } }));
vi.mock('@/features/uploads/uploadsAccess', () => ({ refreshUploadsAccess: vi.fn() }));

const api = vi.mocked(moderationApi);
const ID = '6f1c2b1e-0000-4000-8000-000000000001';

const renderDetail = () =>
    render(
        <MemoryRouter initialEntries={[`/moderation/uploads/${ID}`]}>
            <Routes>
                <Route path="/moderation/uploads/:id" element={<ModerationDetail />} />
            </Routes>
        </MemoryRouter>,
    );

describe('ModerationDetail', () => {
    beforeEach(async () => {
        vi.clearAllMocks();
        reader.props = null;
        await act(() => i18n.changeLanguage('ru'));
    });

    it('holds the rejection until a reason is written', async () => {
        api.getModerationUpload.mockResolvedValue(moderationUpload());
        api.decideUpload.mockResolvedValue(
            moderationUpload({ status: 'rejected', can_approve: false, can_reject: false }),
        );
        renderDetail();

        const reject = await screen.findByRole('button', { name: 'Отклонить' });
        expect(reject).toBeDisabled();

        await userEvent.type(screen.getByLabelText('Причина отказа'), '   ');
        expect(reject).toBeDisabled();

        await userEvent.type(screen.getByLabelText('Причина отказа'), 'Этот перевод уже есть');
        expect(reject).toBeEnabled();
        await userEvent.click(reject);
        expect(api.decideUpload).toHaveBeenCalledWith(ID, 'reject', 'Этот перевод уже есть');
    });

    it('approves with the approve decision and shows the answer', async () => {
        api.getModerationUpload.mockResolvedValue(moderationUpload());
        api.decideUpload.mockResolvedValue(
            moderationUpload({ status: 'approving', can_approve: false, can_reject: false }),
        );
        renderDetail();

        await userEvent.click(await screen.findByRole('button', { name: 'Одобрить' }));
        expect(api.decideUpload).toHaveBeenCalledWith(ID, 'approve');
        expect(await screen.findByText('Публикуется')).toBeInTheDocument();
        // The queue's count everywhere, for the identity the store holds.
        expect(vi.mocked(uploadsAccess.refreshUploadsAccess)).toHaveBeenCalledTimes(1);
        expect(screen.queryByRole('button', { name: 'Одобрить' })).toBeNull();
    });

    it('asks again every 3 s while the approval is being published, and stops once it is', async () => {
        api.getModerationUpload
            .mockResolvedValueOnce(moderationUpload())
            .mockResolvedValueOnce(
                moderationUpload({ status: 'approving', can_approve: false, can_reject: false }),
            )
            .mockResolvedValue(
                moderationUpload({
                    status: 'approved',
                    can_approve: false,
                    can_reject: false,
                    catalog_book_id: 7,
                }),
            );
        api.decideUpload.mockResolvedValue(
            moderationUpload({ status: 'approving', can_approve: false, can_reject: false }),
        );
        renderDetail();
        const approve = await screen.findByRole('button', { name: 'Одобрить' });

        // A fake clock from here on; plain events, as user-event's presses
        // wait on a timeout only a jest clock would move.
        vi.useFakeTimers({ toFake: ['setTimeout', 'clearTimeout'] });
        try {
            fireEvent.click(approve);
            await act(() => vi.advanceTimersByTimeAsync(0));
            expect(screen.getByText('Публикуется')).toBeInTheDocument();
            expect(api.getModerationUpload).toHaveBeenCalledTimes(1);

            await act(() => vi.advanceTimersByTimeAsync(3000));
            expect(api.getModerationUpload).toHaveBeenCalledTimes(2);
            await act(() => vi.advanceTimersByTimeAsync(3000));
            expect(api.getModerationUpload).toHaveBeenCalledTimes(3);
            expect(screen.getByText('В библиотеке')).toBeInTheDocument();

            await act(() => vi.advanceTimersByTimeAsync(15000));
            expect(api.getModerationUpload).toHaveBeenCalledTimes(3);
        } finally {
            vi.useRealTimers();
        }
    });

    it('offers a retry for a failed publication and sends retry', async () => {
        api.getModerationUpload.mockResolvedValue(
            moderationUpload({ status: 'approval_failed', can_approve: false, can_retry: true }),
        );
        api.decideUpload.mockResolvedValue(
            moderationUpload({ status: 'approving', can_approve: false }),
        );
        renderDetail();

        expect(screen.queryByRole('button', { name: 'Одобрить' })).toBeNull();
        await userEvent.click(await screen.findByRole('button', { name: 'Повторить публикацию' }));
        expect(api.decideUpload).toHaveBeenCalledWith(ID, 'retry');
    });

    it('shows metadata and the report as text, never as markup', async () => {
        const hostile = '<img src=x onerror=alert(1)>';
        api.getModerationUpload.mockResolvedValue(
            moderationUpload({
                meta: { title: hostile },
                extracted_meta: { title: hostile, authors: [{ last: '<svg onload=alert(2)>' }] },
                edited_meta: null,
                report: { warnings: ['<script>alert(3)</script>'] },
                similar_books: [
                    { book_id: 5, title: '<a href=javascript:x>t</a>', authors: '', lang: 'ru' },
                ],
            }),
        );
        const { container } = renderDetail();

        expect(await screen.findByRole('heading', { name: hostile })).toBeInTheDocument();
        expect(screen.getByText('<svg onload=alert(2)>')).toBeInTheDocument();
        expect(screen.getByText('<script>alert(3)</script>')).toBeInTheDocument();
        expect(
            container.querySelector('img, svg[onload], script, a[href^="javascript"]'),
        ).toBeNull();
    });

    it('lays the file, the uploader edits and the published values side by side', async () => {
        api.getModerationUpload.mockResolvedValue(
            moderationUpload({
                status: 'approved',
                can_approve: false,
                can_reject: false,
                extracted_meta: { title: 'Стихи', authors: [{ first: 'Н.', last: 'Глазков' }] },
                edited_meta: {
                    title: 'Стихи разных лет',
                    authors: [{ first: 'Николай', last: 'Глазков' }],
                },
                final_meta: {
                    title: 'Стихи разных лет',
                    authors: [{ first: 'Николай', last: 'Глазков' }],
                },
                catalog_book_id: 42,
                decided_by_name: 'oladio',
                decided_at: new Date(Date.now() - 60_000).toISOString(),
            }),
        );
        renderDetail();

        // The file sent for review says what the edits say, so the two share a column.
        expect(await screen.findByRole('columnheader', { name: 'В файле' })).toBeInTheDocument();
        expect(
            screen.getByRole('columnheader', { name: 'Правки / Отправлено' }),
        ).toBeInTheDocument();
        expect(screen.getAllByRole('columnheader')).toHaveLength(3);
        expect(screen.getByRole('cell', { name: 'Н. Глазков' })).toBeInTheDocument();
        expect(screen.getByRole('cell', { name: 'Николай Глазков' })).toBeInTheDocument();
        expect(screen.getByRole('link', { name: 'Открыть в библиотеке' })).toHaveAttribute(
            'href',
            '/books/page/1?book_id=42',
        );
    });

    it('keeps one column when the uploader changed nothing, and names report fields in words', async () => {
        const same = {
            title: 'Стихи разных лет',
            authors: [{ first: 'Николай', last: 'Глазков' }],
            lang: 'ru',
            genres: [],
        };
        api.getModerationUpload.mockResolvedValue(
            moderationUpload({
                extracted_meta: same,
                edited_meta: same,
                final_meta: null,
                report: { dropped_meta: [{ field: 'genres', reason: 'unknown' }] },
            }),
        );
        renderDetail();

        expect(
            await screen.findByRole('columnheader', { name: 'В файле / Правки' }),
        ).toBeInTheDocument();
        // The row's own header column and the one value column.
        expect(screen.getAllByRole('columnheader')).toHaveLength(2);
        expect(screen.getByText('Убраны поля: Жанры')).toBeInTheDocument();
        // A language by its name, as the catalogue names it, not by its code.
        expect(screen.getByRole('cell', { name: 'Русский' })).toBeInTheDocument();
    });

    it('names genres as the catalogue titles them, and an untitled code as itself', async () => {
        const meta = {
            title: 'Стихи разных лет',
            authors: [{ first: 'Николай', last: 'Глазков' }],
            lang: 'ru',
            genres: ['prose_rus_classic', 'zz_not_a_genre'],
        };
        api.getModerationUpload.mockResolvedValue(
            moderationUpload({
                extracted_meta: meta,
                edited_meta: null,
                final_meta: null,
                genre_titles: { prose_rus_classic: 'Русская классика' },
            }),
        );
        renderDetail();
        expect(
            await screen.findByRole('cell', { name: 'Русская классика, zz_not_a_genre' }),
        ).toBeInTheDocument();
    });

    it('names a failure in words, and a class it has no words for by the general ones', async () => {
        api.getModerationUpload.mockResolvedValueOnce(
            moderationUpload({
                status: 'withdrawn',
                error_class: 'account_deleted',
                can_approve: false,
                can_reject: false,
            }),
        );
        const { unmount } = renderDetail();
        expect(
            await screen.findByText('Причина: Аккаунт загрузившего удалён.'),
        ).toBeInTheDocument();
        unmount();

        api.getModerationUpload.mockResolvedValueOnce(
            moderationUpload({
                status: 'approval_failed',
                error_class: 'brand_new_class',
                can_approve: false,
            }),
        );
        renderDetail();
        expect(
            await screen.findByText('Причина: Не получилось. Попробуйте ещё раз.'),
        ).toBeInTheDocument();
        expect(screen.queryByText(/brand_new_class/)).toBeNull();
    });

    it('links the similar books, the same-file upload and notes the other edition', async () => {
        api.getModerationUpload.mockResolvedValue(
            moderationUpload({
                similar_books: [
                    {
                        book_id: 9,
                        title: 'Стихи разных лет',
                        authors: 'Николай Глазков',
                        lang: 'ru',
                    },
                ],
                other_edition: true,
                same_file_upload_id: 'aaaa-bbbb',
            }),
        );
        renderDetail();

        expect(
            await screen.findByRole('link', { name: /Стихи разных лет, Николай Глазков/ }),
        ).toHaveAttribute('href', '/books/page/1?book_id=9');
        expect(
            screen.getByText('Пользователь отметил, что у него другое издание или перевод.'),
        ).toBeInTheDocument();
        expect(
            screen.getByRole('link', { name: 'Тот же файл, что загрузка aaaa-bbbb' }),
        ).toHaveAttribute('href', '/moderation/uploads/aaaa-bbbb');
    });

    it('opens the reader on this upload through the upload client', async () => {
        api.getModerationUpload.mockResolvedValue(moderationUpload());
        renderDetail();

        await userEvent.click(await screen.findByRole('button', { name: 'Читать' }));
        expect(await screen.findByRole('dialog', { name: 'reader' })).toBeInTheDocument();
        expect(reader.props?.bookId).toBe(ID);
        const client = reader.props?.client as { getPreview: unknown } | undefined;
        expect(client).toBeDefined();
        const fetchSpy = vi.fn().mockResolvedValue(new Response('{}', { status: 200 }));
        globalThis.fetch = fetchSpy as unknown as typeof fetch;
        await (client as { getPreview: (id: string) => Promise<unknown> }).getPreview(ID);
        expect(fetchSpy.mock.calls[0][0]).toBe(`/api/uploads/${ID}/preview`);
    });

    it('re-reads the upload when someone else decided it first', async () => {
        api.getModerationUpload
            .mockResolvedValueOnce(moderationUpload())
            .mockResolvedValueOnce(
                moderationUpload({ status: 'rejected', can_approve: false, can_reject: false }),
            );
        api.decideUpload.mockRejectedValue(new ApiError('conflict', 409));
        renderDetail();

        await userEvent.click(await screen.findByRole('button', { name: 'Одобрить' }));
        await waitFor(() => expect(api.getModerationUpload).toHaveBeenCalledTimes(2));
        expect(await screen.findByText('Отклонено')).toBeInTheDocument();
    });
});

describe('ModerationDetail and book requests', () => {
    beforeEach(async () => {
        vi.clearAllMocks();
        await act(() => i18n.changeLanguage('ru'));
    });

    const request = (over: Record<string, unknown> = {}) => ({
        id: 'r-1',
        title: 'Стихи разных лет',
        author: 'Николай Глазков',
        voters: 2,
        status: 'waiting' as const,
        ...over,
    });

    it('says which request the file answers, and who will be written to', async () => {
        api.getModerationUpload.mockResolvedValue(
            moderationUpload({ requests: { linked: request(), similar: [] } }),
        );
        renderDetail();
        expect(
            await screen.findByText(
                'Совпадает с заявкой «Стихи разных лет». Её ждут 2 человека, после одобрения им придёт письмо.',
            ),
        ).toBeInTheDocument();
    });

    it('names a similar request without promising a letter, and links it', async () => {
        api.getModerationUpload.mockResolvedValue(
            moderationUpload({
                requests: {
                    linked: null,
                    similar: [request({ id: 'r-2', title: 'Стихи', voters: 5 })],
                },
            }),
        );
        renderDetail();
        const line = await screen.findByText(/Похоже на заявку «Стихи» \(ждут 5\)/);
        expect(line).not.toHaveTextContent('письмо');
        expect(screen.queryByText(/придёт письмо/)).toBeNull();
        expect(screen.getByRole('link', { name: /Похоже на заявку «Стихи»/ })).toHaveAttribute(
            'href',
            '/moderation/requests#request-r-2',
        );
    });

    it('has no request block while requests are off', async () => {
        api.getModerationUpload.mockResolvedValue(moderationUpload());
        renderDetail();
        await screen.findByRole('button', { name: 'Отклонить' });
        expect(screen.queryByText(/заявк/i)).toBeNull();
    });

    it('names the book year and the edition year apart', async () => {
        const written = String(new Date().getFullYear() - 160);
        const edition = String(new Date().getFullYear() - 5);
        api.getModerationUpload.mockResolvedValue(
            moderationUpload({
                extracted_meta: null,
                edited_meta: null,
                final_meta: null,
                meta: {
                    title: 'Записки',
                    authors: [],
                    lang: 'ru',
                    work_year: written,
                    year: edition,
                },
            } as never),
        );
        renderDetail();
        const written_ = await screen.findByRole('rowheader', { name: 'Год написания' });
        expect(written_.closest('tr')).toHaveTextContent(written);
        const edition_ = screen.getByRole('rowheader', { name: 'Год издания' });
        expect(edition_.closest('tr')).toHaveTextContent(edition);
    });
});
