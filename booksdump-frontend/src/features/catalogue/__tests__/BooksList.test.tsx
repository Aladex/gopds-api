import React from 'react';
import { act, render, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { MemoryRouter, Route, Routes, useLocation, useNavigate } from 'react-router';

import BooksList from '@/features/catalogue/BooksList';
import { CARD_WIDE_QUERY, PHONE_QUERY } from '@/shared/layout/breakpoints';
import { PAGE_TURN, scrollToLoadedList } from '@/shared/layout/landOnList';
import { useBooksQuery } from '@/features/catalogue/hooks/useBooksQuery';
import { downloadViaIframe } from '@/shared/lib/downloadViaIframe';
import * as booksApi from '@/api/books';
import * as authApi from '@/api/auth';
import type { Book, BooksPage } from '@/api/books';
import * as previewApi from '@/api/preview';

// Characterisation tests written before the list is rebuilt on shadcn. They
// cover behaviour rather than markup: which query the route produces, what the
// favourite toggle does on success and on failure, and which controls a
// superuser sees that an ordinary reader does not.

// A stable t: useTranslation must not hand back a fresh function each render,
// or effects keyed on it loop forever.
const translate = (key: string, fallback?: string | object) =>
    typeof fallback === 'string' ? fallback : key;
const translation = { t: translate, i18n: { language: 'ru' } };
vi.mock('react-i18next', () => ({ useTranslation: () => translation }));

vi.mock('@/api/books', () => ({
    listBooks: vi.fn(),
    toggleFavourite: vi.fn(),
}));
vi.mock('@/api/auth', () => ({ getCurrentUser: vi.fn() }));
vi.mock('@/api/admin', () => ({ updateBook: vi.fn() }));

const authState = {
    user: {
        username: 'reader',
        first_name: '',
        last_name: '',
        is_superuser: false,
        books_lang: 'ru',
    },
    updateLang: vi.fn(),
};
vi.mock('@/context/AuthContext', () => ({ useAuth: () => authState }));

const favState = { fav: false, favEnabled: true, setFavEnabled: vi.fn() };
vi.mock('@/context/FavContext', () => ({ useFav: () => favState }));

const authorState = {
    authorId: '',
    setAuthorId: vi.fn(),
};
vi.mock('@/context/AuthorContext', () => ({ useAuthor: () => authorState }));

// The card clears the search box when a reader clicks through to a filtered
// list, so the filter applies rather than a stale query.
const searchBarState = {
    searchItem: '',
    setSearchItem: vi.fn(),
    languages: ['ru'],
    selectedLanguage: 'ru',
    setSelectedLanguage: vi.fn(),
    scopeName: '',
    setScopeName: vi.fn(),
};
vi.mock('@/context/SearchBarContext', () => ({ useSearchBar: () => searchBarState }));

// The real hook returns { state, dispatch }; BooksList derives
// isBookConverting itself from state.convertingBooks.
const conversionState: {
    convertingBooks: { bookID: number; format: string }[];
    conversionErrors: { bookID: number; format: string; message: string }[];
} = { convertingBooks: [], conversionErrors: [] };
const conversionValue = { state: conversionState, dispatch: vi.fn() };
vi.mock('@/context/BookConversionContext', () => ({
    useBookConversion: () => conversionValue,
}));

vi.mock('@/shared/lib/downloadViaIframe', () => ({ downloadViaIframe: vi.fn() }));

vi.mock('@/shared/layout/landOnList', async () => ({
    ...(await vi.importActual<typeof import('@/shared/layout/landOnList')>(
        '@/shared/layout/landOnList',
    )),
    scrollToLoadedList: vi.fn(),
}));

// The cards' Kindle button asks the socket; nothing here sends a book.
const webSocketValue = { isConnected: true, subscribe: vi.fn(), sendToKindle: vi.fn() };
vi.mock('@/context/WebSocketContext', () => ({ useWebSocket: () => webSocketValue }));

// The preview client is mocked at the boundary the dialog uses, so the tests
// below exercise the real dialog: whether the catalogue can reach it at all
// is precisely what they are here to hold.
vi.mock('@/api/preview', async () => {
    const actual = await vi.importActual<typeof import('@/api/preview')>('@/api/preview');
    return {
        ...actual,
        previewClient: { getPreview: vi.fn(), getChunk: vi.fn(), getImage: vi.fn() },
    };
});

// The conversion backdrop is a full-screen MUI modal. It is a separate concern,
// and leaving it in hides the card behind an overlay whenever a conversion is
// in flight.
vi.mock('@/features/catalogue/ConversionBackdrop', () => ({ default: () => null }));

// What a search offers beyond its results has tests of its own; here only
// where the list puts it.
vi.mock('@/features/catalogue/NotFoundActions', () => ({
    default: () => <div data-testid="not-found-actions" />,
    SearchTail: ({ page, totalPages }: { page: number; totalPages: number }) => (
        <div data-testid="search-tail">{`${page}/${totalPages}`}</div>
    ),
}));

const getPreview = vi.mocked(previewApi.previewClient.getPreview);
const listBooks = vi.mocked(booksApi.listBooks);
const toggleFavourite = vi.mocked(booksApi.toggleFavourite);
const getCurrentUser = vi.mocked(authApi.getCurrentUser);

function makeBook(over: Partial<Book> = {}): Book {
    return {
        id: 1,
        title: 'Заклятые в любви',
        authors: [{ id: 7, full_name: 'Райнер Анастасия' }],
        series: [],
        genres: [{ id: 3, genre: 'love_contemporary' }],
        annotation: 'Атмосфера студенческой жизни и уют кампуса.',
        filename: 'book-1',
        cover: true,
        registerdate: '2026-07-07T20:18:00Z',
        docdate: '2024-08-26',
        lang: 'ru',
        fav: false,
        approved: true,
        path: 'fb2-1-2.zip',
        format: 'fb2',
        favorite_count: 0,
        ...over,
    };
}

function renderAt(path: string, route = '/books/page/:page') {
    return render(
        <MemoryRouter initialEntries={[path]}>
            <Routes>
                <Route path={route} element={<BooksList />} />
                <Route path="*" element={<BooksList />} />
            </Routes>
        </MemoryRouter>,
    );
}

beforeEach(() => {
    vi.clearAllMocks();
    authState.user.is_superuser = false;
    conversionState.convertingBooks = [];
    conversionState.conversionErrors = [];
    listBooks.mockResolvedValue({ books: [makeBook()], length: 1 });
    toggleFavourite.mockResolvedValue({ have_favs: true });
    getCurrentUser.mockResolvedValue({
        username: 'reader',
        first_name: '',
        last_name: '',
        is_superuser: false,
        have_favs: true,
    });
});

describe('BooksList query building', () => {
    it('asks for a page worth of books with the reader language', async () => {
        renderAt('/books/page/3');

        await waitFor(() => expect(listBooks).toHaveBeenCalled());
        expect(listBooks).toHaveBeenCalledWith(
            expect.objectContaining({ limit: 10, offset: 20, lang: 'ru' }),
        );
    });

    it('filters by author on the author route', async () => {
        renderAt('/author/42', '/author/:id');

        await waitFor(() => expect(listBooks).toHaveBeenCalled());
        expect(listBooks).toHaveBeenCalledWith(expect.objectContaining({ author: '42' }));
    });

    it('filters by series on the category route', async () => {
        renderAt('/books/find/category/9/1', '/books/find/category/:id/:page');

        await waitFor(() => expect(listBooks).toHaveBeenCalled());
        expect(listBooks).toHaveBeenCalledWith(expect.objectContaining({ series: '9' }));
    });

    it('filters by genre on the genre route', async () => {
        renderAt('/books/find/genre/5/1', '/books/find/genre/:id/:page');

        await waitFor(() => expect(listBooks).toHaveBeenCalled());
        expect(listBooks).toHaveBeenCalledWith(expect.objectContaining({ genre: '5' }));
    });

    it('decodes the title from the url', async () => {
        renderAt(`/search?q=${encodeURIComponent('дюна')}&type=books`, '/search');

        await waitFor(() => expect(listBooks).toHaveBeenCalled());
        expect(listBooks).toHaveBeenCalledWith(expect.objectContaining({ title: 'дюна' }));
    });

    it('asks only for favourites on the favourites route', async () => {
        renderAt('/books/favorite/1', '/books/favorite/:page');

        await waitFor(() => expect(listBooks).toHaveBeenCalled());
        expect(listBooks).toHaveBeenCalledWith(expect.objectContaining({ fav: true }));
    });
});

// A scoped search keeps its query in the URL, so every one of these is also
// the reload case: a cold render with no React context in hand must derive
// the same API query.
describe('BooksList scoped search', () => {
    it('filters an author list by the query in the URL', async () => {
        renderAt(`/author/42?title=${encodeURIComponent('война')}`, '/author/:id');

        await waitFor(() => expect(listBooks).toHaveBeenCalled());
        expect(listBooks).toHaveBeenCalledWith(
            expect.objectContaining({ author: '42', title: 'война' }),
        );
    });

    it('filters a series list by the query in the URL', async () => {
        renderAt(
            `/books/find/category/9/1?title=${encodeURIComponent('война')}`,
            '/books/find/category/:id/:page',
        );

        await waitFor(() => expect(listBooks).toHaveBeenCalled());
        expect(listBooks).toHaveBeenCalledWith(
            expect.objectContaining({ series: '9', title: 'война' }),
        );
    });

    it('filters a genre list by the query in the URL', async () => {
        renderAt(
            `/books/find/genre/5/1?title=${encodeURIComponent('война')}`,
            '/books/find/genre/:id/:page',
        );

        await waitFor(() => expect(listBooks).toHaveBeenCalled());
        expect(listBooks).toHaveBeenCalledWith(
            expect.objectContaining({ genre: '5', title: 'война' }),
        );
    });

    it('filters a collection by the query in the URL', async () => {
        renderAt(
            `/collections/7/page/1?title=${encodeURIComponent('война')}`,
            '/collections/:id/page/:page',
        );

        await waitFor(() => expect(listBooks).toHaveBeenCalled());
        expect(listBooks).toHaveBeenCalledWith(
            expect.objectContaining({ curated_collection: '7', title: 'война' }),
        );
    });

    it('filters favourites by the query in the URL', async () => {
        renderAt(`/books/favorite/1?title=${encodeURIComponent('война')}`, '/books/favorite/:page');

        await waitFor(() => expect(listBooks).toHaveBeenCalled());
        expect(listBooks).toHaveBeenCalledWith(
            expect.objectContaining({ fav: true, title: 'война' }),
        );
    });

    it('pins an exact book when the URL carries one', async () => {
        renderAt(`/author/42?title=${encodeURIComponent('х')}&book_id=555`, '/author/:id');

        await waitFor(() => expect(listBooks).toHaveBeenCalled());
        expect(listBooks).toHaveBeenCalledWith(
            expect.objectContaining({ author: '42', title: 'х', book_id: '555' }),
        );
    });

    it('opens a pinned book whatever book language the reader chose', async () => {
        // A moderator's «open in the library» and the uploader's mail name
        // one book; an English book must not vanish behind a Russian filter.
        renderAt('/books/page/1?book_id=602863');

        await waitFor(() => expect(listBooks).toHaveBeenCalled());
        const query = listBooks.mock.calls[0][0];
        expect(query).toEqual(expect.objectContaining({ book_id: '602863', lang: '' }));
    });

    it('pins an exact book on a broad title search without borrowing an author', async () => {
        // The context may still hold the author whose list the reader came
        // from; a broad title search is broad, and must not inherit it.
        authorState.authorId = '42';
        renderAt(`/search?q=${encodeURIComponent('дюна')}&type=books&book_id=555`, '/search');

        await waitFor(() => expect(listBooks).toHaveBeenCalled());
        const query = listBooks.mock.calls[0][0];
        expect(query).toEqual(expect.objectContaining({ title: 'дюна', book_id: '555' }));
        expect(query.author).toBeUndefined();
    });
});

describe('BooksList landing', () => {
    const matchMedia = window.matchMedia;
    const landedOn = () => vi.mocked(scrollToLoadedList).mock.calls.at(-1)?.[0];

    beforeEach(() => {
        window.matchMedia = ((query: string) => ({
            matches: query === PHONE_QUERY,
            addEventListener: () => {},
            removeEventListener: () => {},
        })) as unknown as typeof window.matchMedia;
        listBooks.mockResolvedValue({ books: [makeBook()], length: 48159 });
    });

    afterEach(() => {
        window.matchMedia = matchMedia;
        authState.user.books_lang = 'ru';
    });

    it('opens a cold page at the top', async () => {
        renderAt('/books/page/3');

        await screen.findByRole('link', { name: 'nextPage' });

        expect(landedOn()).toBe(false);
    });

    it('lands on the list when the phone pager turns the page', async () => {
        renderAt('/books/page/3');

        await userEvent.click(await screen.findByRole('link', { name: 'nextPage' }));
        await waitFor(() => expect(listBooks).toHaveBeenCalledTimes(2));

        expect(landedOn()).toBe(true);
    });

    it('goes to the top when a loaded page is read again, not by the pager', async () => {
        // An edit or a rescan reloads the list where it stands; nothing was turned.
        const Reader: React.FC = () => {
            const { loadBooks } = useBooksQuery();
            const navigate = useNavigate();
            return (
                <>
                    <button
                        type="button"
                        onClick={() => navigate('/books/page/4', { state: PAGE_TURN })}
                    >
                        turn
                    </button>
                    <button type="button" onClick={() => void loadBooks()}>
                        reload
                    </button>
                </>
            );
        };
        render(
            <MemoryRouter initialEntries={['/books/page/3']}>
                <Routes>
                    <Route path="/books/page/:page" element={<Reader />} />
                </Routes>
            </MemoryRouter>,
        );

        await userEvent.click(screen.getByRole('button', { name: 'turn' }));
        await waitFor(() => expect(landedOn()).toBe(true));

        await userEvent.click(screen.getByRole('button', { name: 'reload' }));

        await waitFor(() => expect(landedOn()).toBe(false));
    });

    it('does not land when the language changes on a page turned back to the first', async () => {
        // Page one has nothing to redirect to, so the list reloads on the same
        // location, which still reads as a page turn.
        const tree = () => (
            <MemoryRouter initialEntries={['/books/page/2']}>
                <Routes>
                    <Route path="/books/page/:page" element={<BooksList />} />
                </Routes>
            </MemoryRouter>
        );
        const view = render(tree());
        await userEvent.click(await screen.findByRole('link', { name: 'previousPage' }));
        await waitFor(() => expect(landedOn()).toBe(true));
        await screen.findByRole('link', { name: 'nextPage' });

        authState.user.books_lang = 'en';
        view.rerender(tree());
        await waitFor(() => expect(listBooks).toHaveBeenCalledTimes(3));

        expect(landedOn()).toBe(false);
    });

    it('does not land when the language changes on a turned page', async () => {
        const tree = () => (
            <MemoryRouter initialEntries={['/books/page/3']}>
                <Routes>
                    <Route path="/books/page/:page" element={<BooksList />} />
                </Routes>
            </MemoryRouter>
        );
        const view = render(tree());
        await userEvent.click(await screen.findByRole('link', { name: 'nextPage' }));
        await waitFor(() => expect(landedOn()).toBe(true));

        // The first load after the language moved is the redirect to page one;
        // it reads as a plain push and has no page-turn state.
        authState.user.books_lang = 'en';
        view.rerender(tree());
        await waitFor(() => expect(listBooks).toHaveBeenCalledTimes(3));

        expect(landedOn()).toBe(false);
    });
});

describe('BooksList language change', () => {
    afterEach(() => {
        authState.user.books_lang = 'ru';
    });

    it('resets a deep page to page one of the same list, keeping its search', async () => {
        authState.user.books_lang = 'ru';
        let currentUrl = '';
        const UrlProbe: React.FC = () => {
            const { pathname, search } = useLocation();
            React.useEffect(() => {
                currentUrl = pathname + search;
            }, [pathname, search]);
            return null;
        };
        const tree = () => (
            <MemoryRouter initialEntries={[`/author/42?title=${encodeURIComponent('х')}&page=7`]}>
                <Routes>
                    <Route path="/author/:id" element={<BooksList />} />
                    <Route path="*" element={<BooksList />} />
                </Routes>
                <UrlProbe />
            </MemoryRouter>
        );
        const view = render(tree());

        await waitFor(() => expect(listBooks).toHaveBeenCalled());

        // The reader switches the books language: in the real app that arrives
        // as a context update, here as a mutation plus a render pass. A fresh
        // element each pass — re-rendering the identical reference bails out.
        authState.user.books_lang = 'en';
        view.rerender(tree());

        // Used to drop the reader onto the global first page, losing both the
        // author and the query the deep page belonged to.
        await waitFor(() => expect(currentUrl).toBe(`/author/42?title=${encodeURIComponent('х')}`));
    });
});

// The two addresses that page in the query have no number in the path, so the
// first page is the absence of a parameter rather than a '1' to compare with.
describe('BooksList on an address that pages in the query', () => {
    afterEach(() => {
        authState.user.books_lang = 'ru';
    });

    it('asks for the page the query names', async () => {
        renderAt('/author/42?page=3', '/author/:id');

        await waitFor(() => expect(listBooks).toHaveBeenCalled());
        expect(listBooks).toHaveBeenCalledWith(
            expect.objectContaining({ author: '42', offset: 20 }),
        );
    });

    it('takes a page the query does not name for the first', async () => {
        renderAt('/author/42', '/author/:id');

        await waitFor(() => expect(listBooks).toHaveBeenCalled());
        expect(listBooks).toHaveBeenCalledWith(expect.objectContaining({ offset: 0 }));
    });

    it.each(['0', '-2', 'abc', '2x', ''])('takes page=%s for the first', async (page) => {
        renderAt(`/author/42?page=${page}`, '/author/:id');

        await waitFor(() => expect(listBooks).toHaveBeenCalled());
        expect(listBooks).toHaveBeenCalledWith(expect.objectContaining({ offset: 0 }));
    });

    it('searches for the words of a book search', async () => {
        const query = 'а/б?в%г+д';
        renderAt(`/search?q=${encodeURIComponent(query)}&type=books&page=2`, '/search');

        await waitFor(() => expect(listBooks).toHaveBeenCalled());
        const asked = listBooks.mock.calls[0][0];
        expect(asked).toEqual(expect.objectContaining({ title: query, offset: 10 }));
        expect(asked.author).toBeUndefined();
    });

    it('pages through the list it is on, its filters with it', async () => {
        listBooks.mockResolvedValue({ books: [makeBook()], length: 9 });
        renderAt('/author/42?title=x&page=3', '/author/:id');

        await screen.findByText('Заклятые в любви');
        const pages = screen.getAllByRole('link').map((link) => link.getAttribute('href'));
        expect(pages).toContain('/author/42?title=x&page=4');
        expect(pages).toContain('/author/42?title=x');
    });

    it('filters by the author in an entity address, its id untouched', async () => {
        const id = '01a168d0-a113-741a-b69d-53b91f3c7eb9';
        renderAt(`/author/${id}`, '/author/:id');

        await waitFor(() => expect(listBooks).toHaveBeenCalled());
        expect(listBooks).toHaveBeenCalledWith(expect.objectContaining({ author: id }));
    });

    it('loads the first page when the language changes, instead of going round', async () => {
        // A page with no number used to compare unequal to '1' for ever, so
        // the language reset would keep redirecting to where it already was.
        authState.user.books_lang = 'ru';
        const tree = () => (
            <MemoryRouter initialEntries={['/author/42']}>
                <Routes>
                    <Route path="/author/:id" element={<BooksList />} />
                </Routes>
            </MemoryRouter>
        );
        const view = render(tree());
        await waitFor(() => expect(listBooks).toHaveBeenCalledTimes(1));

        authState.user.books_lang = 'en';
        view.rerender(tree());

        await waitFor(() =>
            expect(listBooks).toHaveBeenLastCalledWith(expect.objectContaining({ lang: 'en' })),
        );
    });
});

describe('BooksList rendering', () => {
    it('renders the books it received', async () => {
        renderAt('/books/page/1');

        expect(await screen.findByText('Заклятые в любви')).toBeInTheDocument();
    });

    it('reports an empty result instead of an empty page', async () => {
        listBooks.mockResolvedValue({ books: [], length: 0 });
        renderAt('/books/page/1');

        expect(await screen.findByText('noBooksFound')).toBeInTheDocument();
    });

    it('offers the search entry points in both empty cards', async () => {
        listBooks.mockResolvedValue({ books: [], length: 0 });
        // Every language: nothing to take off, so the plain card.
        authState.user.books_lang = '';
        const plain = renderAt('/search?q=x&type=books', '/search');
        await screen.findByText('noBooksFound');
        expect(screen.getByTestId('not-found-actions')).toBeInTheDocument();
        plain.unmount();

        authState.user.books_lang = 'ru';
        renderAt('/search?q=x&type=books', '/search');
        await screen.findByText('empty.showAll');
        expect(screen.getByTestId('not-found-actions')).toBeInTheDocument();
    });

    it('hands the tail the page it is on and the count of pages', async () => {
        // The answer's length is the count of pages.
        listBooks.mockResolvedValue({ books: [makeBook()], length: 3 });
        renderAt('/search?q=x&type=books&page=3', '/search');
        await screen.findByText('Заклятые в любви');
        expect(screen.getByTestId('search-tail')).toHaveTextContent('3/3');
    });

    it('says what favourites are for, to a reader who has none', async () => {
        favState.fav = true;
        favState.favEnabled = false;
        listBooks.mockResolvedValue({ books: [], length: 0 });
        renderAt('/books/favorite/1', '/books/favorite/:page');

        expect(await screen.findByText('empty.favouritesTitle')).toBeInTheDocument();
        expect(screen.getByText('empty.favouritesBody')).toBeInTheDocument();
        expect(screen.queryByText('noBooksFound')).toBeNull();
        favState.fav = false;
        favState.favEnabled = true;
    });

    it('names the language when favourites hold nothing in it', async () => {
        favState.fav = true;
        listBooks.mockResolvedValue({ books: [], length: 0 });
        renderAt('/books/favorite/1', '/books/favorite/:page');

        expect(await screen.findByText('empty.favourites')).toBeInTheDocument();
        favState.fav = false;
    });

    it('names the language when a search finds nothing in it', async () => {
        listBooks.mockResolvedValue({ books: [], length: 0 });
        renderAt('/search?q=x&type=books', '/search');

        expect(await screen.findByText('empty.nothing')).toBeInTheDocument();
        expect(screen.getByText('empty.books')).toBeInTheDocument();
    });

    it('offers every language from there, writing it as the sheet does', async () => {
        listBooks.mockResolvedValue({ books: [], length: 0 });
        renderAt('/search?q=x&type=books', '/search');

        await userEvent.click(await screen.findByRole('button', { name: 'empty.showAll' }));

        expect(authState.updateLang).toHaveBeenCalledWith('all');
        expect(searchBarState.setSelectedLanguage).toHaveBeenCalledWith('all');
    });

    it('has no language to blame when every language was searched', async () => {
        authState.user.books_lang = 'all';
        searchBarState.selectedLanguage = 'all';
        listBooks.mockResolvedValue({ books: [], length: 0 });
        renderAt('/search?q=x&type=books', '/search');

        expect(await screen.findByText('noBooksFound')).toBeInTheDocument();
        expect(screen.queryByRole('button', { name: 'empty.showAll' })).toBeNull();
        authState.user.books_lang = 'ru';
        searchBarState.selectedLanguage = 'ru';
    });

    it('renders the empty state when a zero-hit search answers with books: null', async () => {
        // A nil Go slice marshals to JSON null, so an older backend answers a
        // search that matched nothing with { books: null, length: 0 }. The
        // cast bypasses the normalisation listBooks now does at the boundary;
        // what is pinned here is the reducer's own guard against that wire.
        listBooks.mockResolvedValue({ books: null, length: 0 } as unknown as BooksPage);
        renderAt('/books/page/1');

        expect(await screen.findByText('noBooksFound')).toBeInTheDocument();
    });

    /*
     * jsdom reports no media query as matching, so the list hands its cards
     * the narrow layout: the formats are in the «Скачать» sheet, which is the
     * path a phone takes.
     */
    const openDownloads = async () => {
        await userEvent.click(screen.getByRole('button', { name: 'bookDownload' }));
        return within(await screen.findByRole('dialog'));
    };

    it('offers all four download formats', async () => {
        renderAt('/books/page/1');
        await screen.findByText('Заклятые в любви');
        const sheet = await openDownloads();

        // ZIP is the archived FB2.
        for (const format of ['ZIP', 'FB2', 'EPUB', 'MOBI']) {
            expect(sheet.getByRole('button', { name: format })).toBeInTheDocument();
        }
    });

    it('disables a format while that conversion is running', async () => {
        conversionState.convertingBooks = [{ bookID: 1, format: 'epub' }];
        renderAt('/books/page/1');
        await screen.findByText('Заклятые в любви');
        const sheet = await openDownloads();

        // Real disabled buttons, so the guarantee is in the semantics rather
        // than in a pointer-events rule.
        expect(sheet.getByRole('button', { name: 'EPUB' })).toBeDisabled();
        expect(sheet.getByRole('button', { name: 'MOBI' })).toBeEnabled();
    });

    /*
     * The whole path a press takes, from the list's handlers through the card
     * to the button, with the book's own id: the wide rail and the phone's
     * sheet each reach the same download and the same conversion request.
     */
    describe('routes every format to the book it is pressed on', () => {
        const book = makeBook({ id: 41, annotation: 'Длинная аннотация. '.repeat(40) });
        let fetchSpy: ReturnType<typeof vi.spyOn> | undefined;
        let media: ReturnType<typeof vi.spyOn> | undefined;

        beforeAll(() => {
            // vaul's sheet captures the pointer on press; jsdom has no such API.
            Element.prototype.setPointerCapture ??= () => {};
            Element.prototype.releasePointerCapture ??= () => {};
            Element.prototype.hasPointerCapture ??= () => false;
        });

        beforeEach(() => {
            listBooks.mockResolvedValue({ books: [book], length: 1 });
            fetchSpy = vi
                .spyOn(globalThis, 'fetch')
                .mockResolvedValue(new Response(null, { status: 200 }));
        });
        afterEach(() => {
            fetchSpy?.mockRestore();
            media?.mockRestore();
        });

        const expectRouted = async () => {
            const urls = vi.mocked(downloadViaIframe).mock.calls.map(([url]) => url);
            expect(urls).toEqual([
                expect.stringMatching(/\/files\/books\/get\/fb2\/41$/),
                expect.stringMatching(/\/files\/books\/get\/zip\/41$/),
            ]);
            await waitFor(() =>
                expect(conversionValue.dispatch.mock.calls).toEqual([
                    [{ type: 'ADD_CONVERTING_BOOK', payload: { bookID: 41, format: 'epub' } }],
                    [{ type: 'ADD_CONVERTING_BOOK', payload: { bookID: 41, format: 'mobi' } }],
                ]),
            );
        };

        it('from the wide rail', async () => {
            media = vi.spyOn(window, 'matchMedia').mockImplementation(
                (query: string) =>
                    ({
                        matches: query === CARD_WIDE_QUERY,
                        media: query,
                        onchange: null,
                        addListener: () => {},
                        removeListener: () => {},
                        addEventListener: () => {},
                        removeEventListener: () => {},
                        dispatchEvent: () => false,
                    }) as unknown as MediaQueryList,
            );
            renderAt('/books/page/1');
            await screen.findByText(book.title);
            const rail = within(screen.getByTestId('book-actions'));
            expect(rail.getByRole('button', { name: 'FB2' })).toBeInTheDocument();

            for (const format of ['FB2', 'EPUB', 'MOBI', 'ZIP']) {
                await userEvent.click(rail.getByRole('button', { name: format }));
            }
            await expectRouted();
        });

        it('from the phone’s download sheet', async () => {
            renderAt('/books/page/1');
            await screen.findByText(book.title);

            for (const format of ['FB2', 'EPUB', 'MOBI', 'ZIP']) {
                const sheet = await openDownloads();
                await userEvent.click(sheet.getByRole('button', { name: format }));
                await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull());
            }
            await expectRouted();
        });

        // A 503 is the server saying "not now": every conversion is spoken
        // for, or storage is down, and Retry-After says when to come back.
        // That is worth a sentence of its own, not "could not download".
        it('says the server is busy when a download is answered 503', async () => {
            renderAt('/books/page/1');
            await screen.findByText(book.title);
            const sheet = await openDownloads();
            await userEvent.click(sheet.getByRole('button', { name: 'FB2' }));

            // The hidden frame probes the file's address first and reports
            // the status it was answered with.
            const report = vi.mocked(downloadViaIframe).mock.calls.at(-1)?.[1];
            act(() => report?.(503));

            expect(await screen.findByText('downloadErrorBusy')).toBeInTheDocument();
            expect(screen.queryByText('downloadErrorUnknown')).toBeNull();
        });
    });

    // A card with no annotation says nothing about it: a line that says
    // «Нет аннотаций» on a third of the catalogue is noise, not information.
    it('says nothing when a book has no annotation', async () => {
        listBooks.mockResolvedValue({ books: [makeBook({ annotation: '' })], length: 1 });
        renderAt('/books/page/1');
        await screen.findByText('Заклятые в любви');

        expect(screen.queryByText('noAnnotation')).toBeNull();
    });
});

describe('BooksList moderation controls', () => {
    it('shows an ordinary reader only the favourite toggle', async () => {
        renderAt('/books/page/1');
        await screen.findByText('Заклятые в любви');

        expect(screen.queryByRole('button', { name: /bookAdminActions/ })).not.toBeInTheDocument();
    });

    // Behind one menu button rather than three of their own, so the row
    // still fits a phone-width card.
    it('shows a superuser the rescan and edit controls in the admin menu', async () => {
        authState.user.is_superuser = true;
        renderAt('/books/page/1');
        await screen.findByText('Заклятые в любви');

        await userEvent.click(screen.getByRole('button', { name: 'bookAdminActions' }));

        expect(await screen.findByRole('menuitem', { name: 'bookMenuRescan' })).toBeInTheDocument();
        expect(screen.getByRole('menuitem', { name: 'bookMenuEdit' })).toBeInTheDocument();
        expect(screen.getByRole('menuitemcheckbox', { name: 'bookMenuUnapprove' })).toBeChecked();
    });
});

describe('BooksList favourite toggle', () => {
    /** The favourite control is named by its label, as any toggle is. */
    function favouriteButton() {
        return screen.getByRole('button', { name: 'bookFav' });
    }

    it('sends the new state and refreshes the reader', async () => {
        renderAt('/books/page/1');
        await screen.findByText('Заклятые в любви');

        await userEvent.click(favouriteButton());

        await waitFor(() => expect(toggleFavourite).toHaveBeenCalledWith(1, true));
        await waitFor(() => expect(getCurrentUser).toHaveBeenCalled());
    });

    it('keeps the list usable when the toggle fails', async () => {
        toggleFavourite.mockRejectedValue(new Error('nope'));
        renderAt('/books/page/1');
        await screen.findByText('Заклятые в любви');

        await userEvent.click(favouriteButton());

        await waitFor(() => expect(toggleFavourite).toHaveBeenCalled());
        // The book is still listed: a failed toggle must not drop the row.
        expect(screen.getByText('Заклятые в любви')).toBeInTheDocument();
    });
});

// A book's own language is only worth saying when the list is not already
// filtered to one. Reading the whole library is exactly when it is.
describe('BooksList book language', () => {
    afterEach(() => {
        authState.user.books_lang = 'ru';
    });

    it('stays quiet while the catalogue is filtered to one language', async () => {
        authState.user.books_lang = 'ru';
        renderAt('/books/page/1');
        await screen.findByText('Заклятые в любви');

        expect(screen.queryByText(/Русский/)).toBeNull();
    });

    it('names the language of each book once the whole library is on show', async () => {
        authState.user.books_lang = 'all';
        renderAt('/books/page/1');
        await screen.findByText('Заклятые в любви');

        expect(screen.getByText(/Русский/)).toBeInTheDocument();
    });

    it('treats a reader who was never asked as reading everything', async () => {
        authState.user.books_lang = '';
        renderAt('/books/page/1');
        await screen.findByText('Заклятые в любви');

        expect(screen.getByText(/Русский/)).toBeInTheDocument();
    });
});

/**
 * The dialog and the card were built separately and each was green on its own
 * while nothing in the application rendered the dialog at all — a reader had
 * no way to open a book. These tests are about the join, not about either
 * side: they click what a reader clicks and watch for the book's own text.
 */
describe('BooksList opens the reader', () => {
    beforeEach(() => {
        getPreview.mockResolvedValue({
            revision: 'rev-1',
            chunk_count: 1,
            toc: [],
            images: [],
            first_chunk: '<p data-testid="opened-portion">Первые слова книги.</p>',
        });
    });

    it('opens the book the reader asked for, in its own language', async () => {
        // Two books, and the second one is the one clicked. With a single
        // book on the page, wiring that always opens the first — or passes a
        // hardcoded id and language — is indistinguishable from wiring that
        // works.
        listBooks.mockResolvedValue({
            books: [makeBook(), makeBook({ id: 42, title: 'The Other Book', lang: 'en' })],
            length: 2,
        });
        renderAt('/books/page/1');
        await screen.findByText('The Other Book');

        const [, second] = screen.getAllByRole('button', { name: 'bookRead' });
        await userEvent.click(second);

        expect(await screen.findByTestId('opened-portion')).toBeInTheDocument();
        expect(getPreview).toHaveBeenCalledWith(42, expect.anything());
        // And the column is marked with that book's language, which is what
        // hyphenation and screen readers go by.
        expect(screen.getByTestId('preview-text-column')).toHaveAttribute('lang', 'en');
    });

    it('closes the book, and can open it again', async () => {
        // Every other test here only opens the dialog, so the whole closing
        // path was unobserved: replacing onOpenChange with a no-op left the
        // suite green while the book could not be put down.
        renderAt('/books/page/1');
        await screen.findByText('Заклятые в любви');

        await userEvent.click(screen.getByRole('button', { name: 'bookRead' }));
        await screen.findByTestId('opened-portion');

        await userEvent.click(screen.getByRole('button', { name: 'previewClose' }));
        await waitFor(() => expect(screen.queryByTestId('opened-portion')).toBeNull());

        // And the catalogue still works afterwards: a dialog that closes but
        // leaves its book behind would open the next reader on the wrong one.
        await userEvent.click(screen.getByRole('button', { name: 'bookRead' }));
        expect(await screen.findByTestId('opened-portion')).toBeInTheDocument();
        expect(getPreview).toHaveBeenCalledTimes(2);
    });

    it('hands the keyboard back to the control that opened the book', async () => {
        // Measured in Chrome before this was written: closing the dialog left
        // focus on <body>, which drops a keyboard reader at the top of the
        // catalogue. The dialog library is supposed to restore it and did
        // not, so the page does it itself — which is also why this is
        // testable here at all.
        renderAt('/books/page/1');
        await screen.findByText('Заклятые в любви');

        const trigger = screen.getByRole('button', { name: 'bookRead' });
        trigger.focus();
        await userEvent.click(trigger);
        await screen.findByTestId('opened-portion');

        await userEvent.click(screen.getByRole('button', { name: 'previewClose' }));
        await waitFor(() => expect(screen.queryByTestId('opened-portion')).toBeNull());

        expect(trigger).toHaveFocus();
    });
});

describe('BooksList order', () => {
    // The catalogue lists the newest books first and offers no other order:
    // sorting the whole list by author was taken out. A sort left in an old
    // address is not sent to the API either.
    it.each([
        ['the catalogue', '/books/page/3', '/books/page/:page'],
        ['an old sorted address', '/books/page/1?sort=author', '/books/page/:page'],
        [
            'the books of a genre',
            '/books/find/genre/4/2?sort=author',
            '/books/find/genre/:id/:page',
        ],
    ])('%s has no sort control and never asks for a sort', async (_name, path, route) => {
        renderAt(path, route);
        await screen.findByText('Заклятые в любви');
        expect(screen.queryByRole('group', { name: 'sortBy' })).toBeNull();
        expect(screen.queryByRole('button', { name: /sortByAuthor|sortNewest/ })).toBeNull();
        for (const [query] of listBooks.mock.calls) {
            expect(query).not.toHaveProperty('sort');
        }
    });
});
