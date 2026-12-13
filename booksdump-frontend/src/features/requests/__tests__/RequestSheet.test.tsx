import React from 'react';
import { act, render, screen, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { MemoryRouter, Route, Routes, useParams } from 'react-router';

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
const auth = vi.hoisted(() => ({ booksLang: 'ru' }));
vi.mock('@/context/AuthContext', () => ({
    useAuth: () => ({
        user: { username: 'irina_k', is_moderator: false, books_lang: auth.booksLang },
    }),
}));
vi.mock('@/context/SearchBarContext', () => ({
    useSearchBar: () => ({ languages: ['ru', 'en', 'uk'] }),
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

// The book's own page stands in for itself: what matters here is the road to it.
const BookPage: React.FC = () => {
    const { id } = useParams<{ id: string }>();
    return <div>book page {id}</div>;
};

/** The sheet on a page of its own, so that leaving it can be watched. */
const renderSheetOnPage = (query?: string) => {
    const onOpenChange = vi.fn();
    render(
        <MemoryRouter initialEntries={['/requests/mine']}>
            <Routes>
                <Route
                    path="/requests/mine"
                    element={
                        <RequestSheet open onOpenChange={onOpenChange} onDone={vi.fn()} query={query} />
                    }
                />
                <Route path="/books/book/:id" element={<BookPage />} />
            </Routes>
        </MemoryRouter>,
    );
    return { onOpenChange };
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
    beforeAll(() => {
        // Radix Select asks the DOM for pointer capture and scrolling, which
        // jsdom does not implement; the catalogue's tests shim them alike.
        Element.prototype.hasPointerCapture ??= () => false;
        Element.prototype.releasePointerCapture ??= () => undefined;
        Element.prototype.scrollIntoView ??= () => undefined;
    });

    beforeEach(async () => {
        vi.clearAllMocks();
        access.state = { available: true, known: true, summary: summary() };
        auth.booksLang = 'ru';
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

        expect(api.check).toHaveBeenCalledWith('Оккульттрегер', 'Алексей Сальников', 'ru');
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
        // Each book the catalogue seems to have is opened on its own page,
        // from a real link — not read straight away from the sheet.
        const opens = screen.getAllByRole('link', { name: 'Открыть' });
        expect(opens.map((link) => link.getAttribute('href'))).toEqual([
            '/books/book/41',
            '/books/book/42',
        ]);
        expect(screen.queryByRole('button', { name: 'Читать' })).toBeNull();

        await userEvent.click(screen.getByRole('button', { name: 'Всё равно отправить' }));
        expect(api.createRequest).toHaveBeenCalledWith({
            title: 'Берлин. Аденауэрплац',
            author: 'Владимир Сорокин',
            link: '',
            comment: '',
            lang: 'ru',
            saw_book_ids: [41, 42],
        });
    });

    it('opens the catalogue’s book on its own page, and closes on the way', async () => {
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
            ],
        });
        const { onOpenChange } = renderSheetOnPage();
        await fill('Берлин. Аденауэрплац', 'Владимир Сорокин');
        await userEvent.click(screen.getByRole('button', { name: 'Отправить заявку' }));

        await userEvent.click(await screen.findByRole('link', { name: 'Открыть' }));

        expect(await screen.findByText('book page 41')).toBeInTheDocument();
        expect(onOpenChange).toHaveBeenCalledWith(false);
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
                lang: 'ru',
            }),
        );
        await vi.waitFor(() => expect(onDone).toHaveBeenCalled());
        expect(access.refresh).toHaveBeenCalled();
    });

    // Dogfood 10.12: a Russian reader asked for «Flatland», and the request
    // was Russian, so the English book could never be found for it.
    it('asks in the reader’s books language unless another is chosen', async () => {
        api.check.mockResolvedValue(nothingFound);
        api.createRequest.mockResolvedValue({ result: 'created', request: ownRequest() });
        renderSheet();
        const language = screen.getByRole('combobox', { name: 'Язык' });
        expect(language).toHaveTextContent('Русский');
        await fill('Flatland', 'Edwin Abbott');
        await userEvent.click(language);
        await userEvent.click(await screen.findByRole('option', { name: 'English' }));
        expect(language).toHaveTextContent('English');
        await userEvent.click(screen.getByRole('button', { name: 'Отправить заявку' }));
        await vi.waitFor(() =>
            expect(api.createRequest).toHaveBeenCalledWith({
                title: 'Flatland',
                author: 'Edwin Abbott',
                link: '',
                comment: '',
                lang: 'en',
            }),
        );
        expect(api.check).toHaveBeenCalledWith('Flatland', 'Edwin Abbott', 'en');
    });

    // Review 10.12: «Показать на всех языках» stores the catalogue filter
    // 'all' as the books language; it is no language to buy a book in.
    it('asks a reader of all languages in the interface language, never in «all»', async () => {
        auth.booksLang = 'all';
        api.check.mockResolvedValue(nothingFound);
        api.createRequest.mockResolvedValue({ result: 'created', request: ownRequest() });
        renderSheet();
        const language = screen.getByRole('combobox', { name: 'Язык' });
        expect(language).toHaveTextContent('Русский');
        await userEvent.click(language);
        expect(
            (await screen.findAllByRole('option')).map((option) => option.textContent),
        ).not.toContain('all');
        await userEvent.keyboard('{Escape}');
        await fill('Улитка на склоне');
        await userEvent.click(screen.getByRole('button', { name: 'Отправить заявку' }));
        await vi.waitFor(() =>
            expect(api.createRequest).toHaveBeenCalledWith(expect.objectContaining({ lang: 'ru' })),
        );
        expect(api.check).toHaveBeenCalledWith('Улитка на склоне', '', 'ru');
    });

    it('puts a concrete books language before the interface one', () => {
        auth.booksLang = 'en';
        renderSheet();
        expect(screen.getByRole('combobox', { name: 'Язык' })).toHaveTextContent('English');
    });

    it('follows the interface language for a reader of all languages', async () => {
        auth.booksLang = 'all';
        await act(() => i18n.changeLanguage('en'));
        renderSheet();
        expect(screen.getByRole('combobox', { name: 'Language' })).toHaveTextContent('English');
    });

    it('puts a refused language at its field', async () => {
        api.check.mockRejectedValue(
            new ApiError('invalid', 422, {
                body: { error: 'invalid', fields: { lang: 'bad_lang' } },
            }),
        );
        renderSheet();
        await fill('Flatland');
        await userEvent.click(screen.getByRole('button', { name: 'Отправить заявку' }));
        const language = screen.getByRole('combobox', { name: 'Язык' });
        expect(await screen.findByText('Такого языка нет в списке')).toBeInTheDocument();
        expect(language).toHaveAttribute('aria-invalid', 'true');
        expect(language).toHaveAccessibleDescription('Такого языка нет в списке');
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
