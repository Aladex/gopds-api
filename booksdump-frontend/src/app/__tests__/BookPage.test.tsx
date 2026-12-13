import React, { createContext, useEffect } from 'react';
import { act, render, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { MemoryRouter, useLocation } from 'react-router';

import i18n from '@/app/i18n';
import AppWrapper from '@/app/App';
import * as booksApi from '@/api/books';
import type { Book, BookVariantRow } from '@/api/books';
import type { User } from '@/api/auth';
import type { useAuth } from '@/context/AuthContext';

/*
 * The book's own page, reached through the application's real route table:
 * /books/book/<id> is the page itself, behind the login like the rest of the
 * catalogue, and shows the one card opened, with none of the feed around it.
 * Everything that talks to the server is stood in for; the routes, the
 * private frame, the list line and the card are real.
 */

type Session = ReturnType<typeof useAuth>;
/** The reader as the account context holds them: there may be none. */
type Account = Extract<Session, { user: unknown }>['user'];

const ctx = vi.hoisted(() => {
    const passthrough = ({ children }: { children?: React.ReactNode }) => children;
    return {
        // Filled in by the module below once its imports are in.
        AuthContext: undefined as unknown,
        session: {
            isAuthenticated: true,
            isLoaded: true,
            isLoading: false,
            csrfToken: null,
            setUser: vi.fn(),
            updateUser: vi.fn(),
            login: vi.fn(),
            logout: vi.fn(),
            updateLang: vi.fn(),
            refreshToken: vi.fn(),
            getCsrfToken: vi.fn(),
            setResetFavCallback: vi.fn(),
        },
        // Changes the reader under a page that is already mounted.
        setUser: (_user: Account) => {},
        fav: { fav: false, favEnabled: true },
        author: {
            authorId: '',
            authorName: null,
            setAuthorId: vi.fn(),
            setAuthorName: vi.fn(),
            clearAuthorId: vi.fn(),
        },
        search: {
            searchItem: '',
            setSearchItem: vi.fn(),
            languages: [],
            languagesLoaded: false,
            selectedLanguage: 'ru',
            setSelectedLanguage: vi.fn(),
            scopeName: '',
            setScopeName: vi.fn(),
        },
        conversion: {
            state: { convertingBooks: [], conversionErrors: [] },
            dispatch: vi.fn(),
        },
        socket: {
            isConnected: true,
            subscribe: vi.fn(),
            sendToKindle: vi.fn(),
            sendToTelegram: vi.fn(),
        },
        passthrough,
    };
});

vi.mock('@/context/AuthContext', async () => {
    const { useContext } = await import('react');
    // The account is read through a context of the test's own, so that a
    // change of it reaches a page that is already mounted.
    return { useAuth: () => useContext(ctx.AuthContext as React.Context<Session | null>) };
});
vi.mock('@/context/FavContext', () => ({
    FavProvider: ctx.passthrough,
    useFav: () => ctx.fav,
}));
vi.mock('@/context/AuthorContext', () => ({
    AuthorProvider: ctx.passthrough,
    useAuthor: () => ctx.author,
}));
vi.mock('@/context/SearchBarContext', () => ({
    SearchBarProvider: ctx.passthrough,
    useSearchBar: () => ctx.search,
}));
vi.mock('@/context/BookConversionContext', () => ({
    BookConversionProvider: ctx.passthrough,
    useBookConversion: () => ctx.conversion,
}));
vi.mock('@/context/WebSocketContext', () => ({
    WebSocketProvider: ctx.passthrough,
    useWebSocket: () => ctx.socket,
}));
vi.mock('@/context/InterfaceLanguageContext', () => ({
    InterfaceLanguageProvider: ctx.passthrough,
}));

// The page's own frame: the shell around a private page is not what these
// tests are about, and each part asks the server for something.
vi.mock('@/shared/layout/Header', () => ({ default: () => null }));
vi.mock('@/shared/layout/Footer', () => ({ default: () => null }));
vi.mock('@/shared/layout/SectionRow', () => ({ default: () => null }));
vi.mock('@/shared/layout/InterfaceLanguageToggle', () => ({ default: () => null }));
vi.mock('@/features/profile/ProfileDrawer', () => ({ default: () => null }));
vi.mock('@/features/profile/ProfileDialog', () => ({ default: () => null }));
vi.mock('@/features/catalogue/LanguagePrompt', () => ({ default: () => null }));
vi.mock('@/features/catalogue/ConversionBackdrop', () => ({ default: () => null }));
vi.mock('@/shared/ui/sonner', () => ({ Toaster: () => null }));
vi.mock('@/features/auth/room/RoomVideo', () => ({
    default: () => <div data-testid="auth-scene" />,
}));

vi.mock('@/shared/lib/downloadViaIframe', () => ({ downloadViaIframe: vi.fn() }));
vi.mock('@/shared/layout/landOnList', async () => ({
    ...(await vi.importActual<typeof import('@/shared/layout/landOnList')>(
        '@/shared/layout/landOnList',
    )),
    scrollToLoadedList: vi.fn(),
}));

vi.mock('@/api/system', () => ({ getDonateMethods: vi.fn().mockResolvedValue([]) }));
vi.mock('@/api/telegram', async () => ({
    ...(await vi.importActual<typeof import('@/api/telegram')>('@/api/telegram')),
    getBotStatus: vi.fn().mockResolvedValue({ state: 'not_connected' }),
}));
vi.mock('@/api/books', () => ({
    listBooks: vi.fn(),
    toggleFavourite: vi.fn(),
    getBookVariants: vi.fn(),
}));
vi.mock('@/api/auth', () => ({ getCurrentUser: vi.fn() }));
vi.mock('@/api/admin', () => ({ updateBook: vi.fn() }));

const listBooks = vi.mocked(booksApi.listBooks);
const toggleFavourite = vi.mocked(booksApi.toggleFavourite);
const getBookVariants = vi.mocked(booksApi.getBookVariants);

/** The signed-in reader as the tests set them up. */
const reader = (over: Partial<User> = {}): Account =>
    ({
        username: 'reader',
        first_name: '',
        last_name: '',
        is_superuser: false,
        books_lang: 'ru',
        ...over,
    }) as Account;

const AuthContext = createContext<Session | null>(null);
ctx.AuthContext = AuthContext;

/**
 * The account, as a context of the test's own: a signed-in reader whose
 * books language the test can change under a page that is already mounted.
 * The reader is state, so a change reaches the page as a new value, which is
 * how the application reads a changed account.
 */
const Session: React.FC<React.PropsWithChildren<{ user: Account }>> = ({
    user: first,
    children,
}) => {
    const [user, setUser] = React.useState(first);
    useEffect(() => {
        ctx.setUser = setUser;
    }, [setUser]);
    return (
        <AuthContext.Provider value={{ ...ctx.session, user } as unknown as Session}>
            {children}
        </AuthContext.Provider>
    );
};

const makeBook = (id: number, title: string, over: Partial<Book> = {}): Book => ({
    id,
    title,
    authors: [{ id: 7, full_name: 'Агата Кристи' }],
    series: [],
    genres: [{ id: 3, genre: 'detective' }],
    annotation: 'Десять незнакомцев оказываются на острове. '.repeat(12),
    filename: `book-${id}`,
    cover: false,
    registerdate: '',
    docdate: '',
    lang: 'ru',
    fav: false,
    approved: true,
    path: `lib/book-${id}`,
    format: 'fb2',
    favorite_count: 0,
    ...over,
});

/** One file of a card of variants, told from the other by its translator. */
const file = (id: number, translator: string, isDefault: boolean): BookVariantRow => ({
    ...makeBook(id, 'Мышеловка', { translators: [translator] }),
    lineage: `document-${id}`,
    latest: true,
    rank: isDefault ? 1 : 2,
    tag: '',
    doc_version: '1',
    default: isDefault,
});

/**
 * Where the router stands: the address as the address bar would show it, and
 * the entry's own key, which changes on any navigation, even one to the same
 * address.
 */
const Where: React.FC = () => {
    const { pathname, search, key } = useLocation();
    return (
        <>
            <output data-testid="where">{pathname + search}</output>
            <output data-testid="where-key">{key}</output>
        </>
    );
};

const treeAt = (path: string, user: Account = reader()) => (
    <MemoryRouter initialEntries={[path]}>
        <Session user={user}>
            <Where />
            <AppWrapper />
        </Session>
    </MemoryRouter>
);

/** The page at an address, for a signed-in reader who reads Russian. */
const renderAt = (path: string) => render(treeAt(path));

const errorHeading = () => screen.findByRole('heading', { name: 'Этой страницы не существует' });
const pager = () => screen.queryByRole('navigation', { name: /pagination|страниц/i });

describe('the book’s own page', () => {
    beforeEach(async () => {
        vi.clearAllMocks();
        document.title = '';
        listBooks.mockResolvedValue({ books: [makeBook(828467, 'Мышеловка')], length: 1 });
        await act(() => i18n.changeLanguage('ru'));
    });

    it('shows the one card, opened, without the feed chrome', async () => {
        renderAt('/books/book/828467');

        expect(await screen.findByRole('heading', { name: 'Мышеловка' })).toBeInTheDocument();
        expect(screen.getAllByTestId('book-card')).toHaveLength(1);
        // Asked for by its id, with the language filter off and one card.
        expect(listBooks).toHaveBeenCalledTimes(1);
        expect(listBooks).toHaveBeenCalledWith(
            expect.objectContaining({ book_id: '828467', lang: '', limit: 1, offset: 0 }),
        );

        // The card is the page: no pager, no list heading, no «nothing found».
        expect(pager()).toBeNull();
        expect(screen.queryByTestId('list-line')).toBeNull();
        expect(screen.queryByText('Книги не найдены')).toBeNull();

        // Open from the start: the details are laid out in full, and the one
        // control over them says so.
        const details = screen.getByTestId('card-details');
        expect(details).toBeVisible();
        expect(details).toHaveAttribute('data-state', 'open');
        expect(screen.getByRole('button', { name: 'Свернуть' })).toHaveAttribute(
            'aria-expanded',
            'true',
        );

        // Every action the card has in the feed is here.
        expect(screen.getByRole('button', { name: 'Читать' })).toBeInTheDocument();
        expect(screen.getByRole('button', { name: 'Скачать' })).toBeInTheDocument();
        expect(screen.getByRole('button', { name: 'Избранное' })).toBeInTheDocument();

        // The address is the book's, and the tab carries its title.
        expect(screen.getByTestId('where')).toHaveTextContent('/books/book/828467');
        expect(document.title).toBe('Мышеловка');
    });

    it('never pages, whatever count the answer carries', async () => {
        // A list pinned to one book has one page; should an answer say
        // otherwise, the page still draws no way onward.
        listBooks.mockResolvedValue({ books: [makeBook(828467, 'Мышеловка')], length: 7 });
        renderAt('/books/book/828467');

        expect(await screen.findByRole('heading', { name: 'Мышеловка' })).toBeInTheDocument();
        expect(pager()).toBeNull();
        expect(screen.queryByRole('button', { name: /Перейти на страницу/ })).toBeNull();
    });

    it.each(['abc', '0', '-5', '12abc', '042', '1.5'])(
        'renders the 404 page for id %s without asking the list',
        async (id) => {
            renderAt(`/books/book/${id}`);

            // The site's own 404, at its own address: nothing was asked.
            expect(await errorHeading()).toBeInTheDocument();
            expect(screen.getByTestId('where')).toHaveTextContent('/404');
            expect(screen.queryByTestId('book-card')).toBeNull();
            expect(listBooks).not.toHaveBeenCalled();
            expect(document.title).toBe('Ошибка');
        },
    );

    it('renders the 404 page when the list returns no book', async () => {
        listBooks.mockResolvedValue({ books: [], length: 0 });
        renderAt('/books/book/828467');

        expect(await errorHeading()).toBeInTheDocument();
        expect(screen.getByTestId('where')).toHaveTextContent('/404');
        // Not the feed's «nothing found»: there is no list here to search on.
        expect(screen.queryByText('Книги не найдены')).toBeNull();
        expect(screen.queryByTestId('book-card')).toBeNull();
        expect(document.title).toBe('Ошибка');
    });

    it('renders the 404 page when the list refuses the id', async () => {
        // A number too large for the server is still a number to the address.
        listBooks.mockRejectedValue(new Error('bad_request'));
        renderAt('/books/book/828467');

        expect(await errorHeading()).toBeInTheDocument();
        expect(screen.queryByTestId('book-card')).toBeNull();
    });

    it('shows a secondary edition by its own id', async () => {
        const card = { key: 'card-100', count: 2, kind: 'variants' as const };
        listBooks.mockResolvedValue({
            books: [makeBook(200, 'Мышеловка', { variants: card })],
            length: 1,
        });
        getBookVariants.mockResolvedValue({
            key: 'card-100',
            kind: 'variants',
            count: 2,
            default_id: 100,
            variants: [file(100, 'Анна Первая', true), file(200, 'Борис Второй', false)],
        });
        renderAt('/books/book/200');

        expect(await screen.findByRole('heading', { name: 'Мышеловка' })).toBeInTheDocument();
        expect(listBooks).toHaveBeenCalledWith(expect.objectContaining({ book_id: '200' }));

        // What the card does, it does to the edition the address names.
        await userEvent.click(screen.getByRole('button', { name: 'Избранное' }));
        await waitFor(() => expect(toggleFavourite).toHaveBeenCalledWith(200, true));

        // The card is the one that carries the edition, and it is open on
        // that edition: its control lists every file, the named one shown.
        // (A label shortens a translator to initials and surname.)
        await userEvent.click(await screen.findByTestId('variant-chip'));
        const sheet = await screen.findByRole('dialog');
        const rows = await within(sheet).findAllByRole('listitem');
        expect(rows).toHaveLength(2);
        expect(rows.filter((row) => within(row).queryByText(/Первая/))).toHaveLength(1);
        const named = rows.filter((row) => within(row).queryByText(/Второй/));
        expect(named).toHaveLength(1);
        expect(within(named[0]).getByRole('button')).toHaveAttribute('aria-current', 'true');
        expect(getBookVariants).toHaveBeenCalledWith(200);
    });

    it('ignores the reader language filter', async () => {
        // The reader reads English; the book is Russian. On its own page the
        // book is not hidden, and the card says which language it is in.
        render(treeAt('/books/book/828467', reader({ books_lang: 'en' })));

        expect(await screen.findByRole('heading', { name: 'Мышеловка' })).toBeInTheDocument();
        expect(listBooks).toHaveBeenCalledWith(
            expect.objectContaining({ lang: '', book_id: '828467' }),
        );
        expect(screen.getByText(/Русский/)).toBeInTheDocument();
    });

    it('stays where it is when the reader changes the books language', async () => {
        // Every list starts over at its first page when the books language
        // changes. The book's page has no page, and nothing on it was
        // filtered by that language, so it takes no navigation at all — it
        // used to be sent on to /books/book/1, which is no page.
        renderAt('/books/book/828467');
        expect(await screen.findByRole('heading', { name: 'Мышеловка' })).toBeInTheDocument();
        const key = screen.getByTestId('where-key').textContent;

        await act(() => ctx.setUser(reader({ books_lang: 'en' })));

        expect(screen.getByTestId('where')).toHaveTextContent('/books/book/828467');
        expect(screen.getByTestId('where-key')).toHaveTextContent(key ?? '');
        expect(await screen.findByRole('heading', { name: 'Мышеловка' })).toBeInTheDocument();
    });
});
