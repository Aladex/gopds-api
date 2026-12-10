import React from 'react';
import { act, render, screen, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { MemoryRouter } from 'react-router';

import i18n from '@/app/i18n';
import { ApiError } from '@/api/errors';
import * as requestsApi from '@/api/requests';
import RequestSheet from '@/features/requests/RequestSheet';
import {
    daysAgo,
    ownRequest,
    publicRequest,
    summary,
} from '@/features/requests/__tests__/fixtures';

vi.mock('@/api/requests', async (importOriginal) => ({
    ...(await importOriginal<typeof import('@/api/requests')>()),
    check: vi.fn(),
    createRequest: vi.fn(),
    vote: vi.fn(),
}));

const access = vi.hoisted(() => ({
    state: { available: true, known: true, summary: undefined as unknown },
    refresh: vi.fn(),
}));
vi.mock('@/features/requests/useRequestsAvailable', () => ({
    useRequestsAvailable: () => access.state,
    refreshRequestsAccess: access.refresh,
}));
vi.mock('@/context/AuthContext', () => ({
    useAuth: () => ({ user: { username: 'irina_k', is_moderator: false } }),
}));
vi.mock('@/features/catalogue/BookPreviewDialog', () => ({
    default: ({ open, bookId }: { open: boolean; bookId: number | null }) =>
        open ? <div role="dialog" aria-label={`reader ${String(bookId)}`} /> : null,
}));
vi.mock('sonner', () => ({ toast: { success: vi.fn(), error: vi.fn(), info: vi.fn() } }));

const api = vi.mocked(requestsApi);

const renderSheet = (query?: string) => {
    const onOpenChange = vi.fn();
    const onDone = vi.fn();
    render(
        <MemoryRouter>
            <RequestSheet open onOpenChange={onOpenChange} onDone={onDone} query={query} />
        </MemoryRouter>,
    );
    return { onOpenChange, onDone };
};

const fill = async (title: string, author = '') => {
    const titleField = screen.getByLabelText('Название');
    await userEvent.clear(titleField);
    await userEvent.type(titleField, title);
    if (author) await userEvent.type(screen.getByLabelText('Автор'), author);
};

const nothingFound = {
    catalog: [],
    request: null,
    open_own: 2,
    open_limit: 10,
};

describe('RequestSheet', () => {
    beforeEach(async () => {
        vi.clearAllMocks();
        access.state = { available: true, known: true, summary: summary() };
        await act(() => i18n.changeLanguage('ru'));
    });

    it('pre-fills the title from the search, and says so', () => {
        renderSheet('оккульттрегер');
        expect(screen.getByLabelText('Название')).toHaveValue('оккульттрегер');
        expect(screen.getByText('Подставлено из поиска')).toBeInTheDocument();
        expect(screen.getByText('Открытых заявок у вас 2 из 10.')).toBeInTheDocument();
        expect(
            screen.getByText(/Кто попросил, ссылку и комментарий видят только модераторы/),
        ).toBeInTheDocument();
    });

    it('turns into «Я тоже жду» when the book is already asked for, and votes', async () => {
        api.check.mockResolvedValue({
            ...nothingFound,
            request: publicRequest({ voters: 4 }),
        });
        api.vote.mockResolvedValue({ request: ownRequest({ voters: 5 }) });
        const { onOpenChange, onDone } = renderSheet();
        await fill('Оккульттрегер', 'Алексей Сальников');
        await userEvent.type(screen.getByLabelText(/Где продаётся/), 'litres.ru/book/1');
        await userEvent.type(screen.getByLabelText(/Комментарий/), 'издание 2023 года');
        await userEvent.click(screen.getByRole('button', { name: 'Отправить заявку' }));

        expect(await screen.findByText('Эту книгу уже ждут 4 человека')).toBeInTheDocument();
        expect(
            screen.getByText('Ваш комментарий и ссылку на магазин модераторы тоже увидят.'),
        ).toBeInTheDocument();
        await userEvent.click(screen.getByRole('button', { name: 'Я тоже жду' }));

        expect(api.check).toHaveBeenCalledWith('Оккульттрегер', 'Алексей Сальников');
        expect(api.vote).toHaveBeenCalledWith(publicRequest().id, {
            link: 'litres.ru/book/1',
            comment: 'издание 2023 года',
        });
        expect(api.createRequest).not.toHaveBeenCalled();
        expect(onOpenChange).toHaveBeenCalledWith(false);
        expect(onDone).toHaveBeenCalled();
    });

    it('shows the catalogue’s books, and «Всё равно отправить» sends their ids', async () => {
        api.check.mockResolvedValue({
            ...nothingFound,
            catalog: [
                {
                    book_id: 41,
                    title: 'Берлин, Аденауэрплатц',
                    authors: 'Владимир Сорокин',
                    lang: 'ru',
                    added: daysAgo(7),
                },
                {
                    book_id: 42,
                    title: 'Берлин',
                    authors: 'Владимир Сорокин',
                    lang: 'ru',
                    added: daysAgo(30),
                },
            ],
        });
        api.createRequest.mockResolvedValue({
            result: 'created',
            request: ownRequest({ title: 'Берлин. Аденауэрплац' }),
        });
        renderSheet();
        await fill('Берлин. Аденауэрплац', 'Владимир Сорокин');
        await userEvent.click(screen.getByRole('button', { name: 'Отправить заявку' }));

        expect(await screen.findByText('Похоже, она уже есть в библиотеке')).toBeInTheDocument();
        expect(screen.getByText('Вы просите')).toBeInTheDocument();
        expect(screen.getByText('Берлин, Аденауэрплатц')).toBeInTheDocument();
        await userEvent.click(screen.getAllByRole('button', { name: 'Читать' })[0]);
        expect(screen.getByRole('dialog', { name: 'reader 41' })).toBeInTheDocument();

        await userEvent.click(screen.getByRole('button', { name: 'Всё равно отправить' }));
        expect(api.createRequest).toHaveBeenCalledWith({
            title: 'Берлин. Аденауэрплац',
            author: 'Владимир Сорокин',
            link: '',
            comment: '',
            saw_book_ids: [41, 42],
        });
    });

    it('creates straight away when nothing matches', async () => {
        api.check.mockResolvedValue(nothingFound);
        api.createRequest.mockResolvedValue({ result: 'created', request: ownRequest() });
        const { onDone } = renderSheet();
        await fill('Справочник садовода Сибири');
        await userEvent.click(screen.getByRole('button', { name: 'Отправить заявку' }));
        await vi.waitFor(() =>
            expect(api.createRequest).toHaveBeenCalledWith({
                title: 'Справочник садовода Сибири',
                author: '',
                link: '',
                comment: '',
            }),
        );
        await vi.waitFor(() => expect(onDone).toHaveBeenCalled());
        expect(access.refresh).toHaveBeenCalled();
    });

    it('puts the server’s field errors at their fields', async () => {
        api.check.mockRejectedValue(
            new ApiError('invalid', 422, {
                body: { error: 'invalid', fields: { title: 'empty', link: 'bad_link' } },
            }),
        );
        renderSheet();
        await fill(' ');
        await userEvent.type(screen.getByLabelText(/Где продаётся/), 'не ссылка');
        await userEvent.click(screen.getByRole('button', { name: 'Отправить заявку' }));

        const title = screen.getByLabelText('Название');
        const link = screen.getByLabelText(/Где продаётся/);
        expect(await screen.findByText('Без названия отправить нельзя')).toBeInTheDocument();
        expect(title).toHaveAttribute('aria-invalid', 'true');
        expect(title).toHaveAccessibleDescription('Без названия отправить нельзя');
        expect(link).toHaveAccessibleDescription('Это не похоже на ссылку на сайт');
        expect(screen.getByLabelText('Автор')).not.toHaveAttribute('aria-invalid', 'true');
    });

    it('holds the send at the open limit and links «Мои заявки»', async () => {
        access.state = {
            available: true,
            known: true,
            summary: summary({ open_own: 10, open_limit: 10 }),
        };
        renderSheet('что-нибудь');
        expect(screen.getByRole('button', { name: 'Отправить заявку' })).toBeDisabled();
        expect(screen.getByRole('link', { name: 'Мои заявки' })).toHaveAttribute(
            'href',
            '/requests/mine',
        );
    });

    it('holds the send when the create answers open_limit', async () => {
        api.check.mockResolvedValue(nothingFound);
        api.createRequest.mockRejectedValue(
            new ApiError('open', 429, { body: { error: 'open_limit' } }),
        );
        renderSheet('что-нибудь');
        await userEvent.click(screen.getByRole('button', { name: 'Отправить заявку' }));
        expect(await screen.findByRole('link', { name: 'Мои заявки' })).toBeInTheDocument();
        expect(screen.getByRole('button', { name: 'Отправить заявку' })).toBeDisabled();
    });

    it('says when the daily limit frees', async () => {
        api.check.mockResolvedValue(nothingFound);
        api.createRequest.mockRejectedValue(
            new ApiError('daily', 429, { body: { error: 'daily_limit', retry_after: 3 * 3600 } }),
        );
        renderSheet('что-нибудь');
        await userEvent.click(screen.getByRole('button', { name: 'Отправить заявку' }));
        const alert = await screen.findByRole('alert');
        expect(
            within(alert).getByText(/Следующую можно будет отправить через 3 часа/),
        ).toBeInTheDocument();
    });
});
