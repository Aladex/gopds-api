import React, { createContext, useEffect, useState } from 'react';
import { render, screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { MemoryRouter, useLocation } from 'react-router';

import AppWrapper from '@/app/App';
import * as booksApi from '@/api/books';
import * as authApi from '@/api/auth';
import { ApiError } from '@/api/errors';
import type { Book } from '@/api/books';
import type { User } from '@/api/auth';
import type { useAuth } from '@/context/AuthContext';

/*
 * A logged-out visitor who opens a private address — a book's page from a
 * mail, a search someone shared — is sent to the login screen, and that
 * screen used to forget where they were going: after signing in they stood on
 * the catalogue's first page. The address now travels in the login address,
 * and only an address on this site is honoured.
 *
 * Reached through the application's real route table, with the real login
 * form; everything that talks to the server is stood in for.
 */

type Session = ReturnType<typeof useAuth>;

/** Who is signed in: whether anyone, and who. */
type Reader = { signedIn: boolean; user: User | null };

const ctx = vi.hoisted(() => {
    const passthrough = ({ children }: { children?: React.ReactNode }) => children;
    return {
        // Filled in by the module below once its imports are in.
        AuthContext: undefined as unknown,
        // Changes the reader under pages that are already mounted.
        setReader: (_next: Reader) => {},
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
    // The account is read through a context of the test's own, so that the
    // login form's setUser reaches every page the way the real one does.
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

// A stable t: useTranslation must not hand back a fresh function each render,
// or effects keyed on it loop forever.
const translate = (key: string, fallback?: string | object) =>
    typeof fallback === 'string' ? fallback : key;
const translation = { t: translate, i18n: { language: 'ru' } };
vi.mock('react-i18next', () => ({ useTranslation: () => translation }));

// The shell around a page and the parts of the sign-in card that are not the
// form itself: each asks the server or the viewport for something.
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
vi.mock('@/api/admin', () => ({ updateBook: vi.fn() }));
vi.mock('@/api/auth', () => ({
    login: vi.fn(),
    getCurrentUser: vi.fn(),
    resendActivation: vi.fn(),
}));

const listBooks = vi.mocked(booksApi.listBooks);
const login = vi.mocked(authApi.login);

const account: User = {
    username: 'reader',
    first_name: '',
    last_name: '',
    is_superuser: false,
    books_lang: 'ru',
};

const SIGNED_OUT: Reader = { signedIn: false, user: null };
const SIGNED_IN: Reader = { signedIn: true, user: account };

const AuthContext = createContext<Session | null>(null);
ctx.AuthContext = AuthContext;

/**
 * The account, as a context of the test's own: whether the reader is signed
 * in is state, and the login form's setUser changes it, so that every page
 * that asks sees the change at once — as it does behind the real provider.
 */
const Session: React.FC<React.PropsWithChildren<{ reader: Reader }>> = ({
    reader: first,
    children,
}) => {
    const [reader, setReader] = useState<Reader>(first);
    useEffect(() => {
        ctx.setReader = setReader;
    }, [setReader]);
    const value: Session = {
        isAuthenticated: reader.signedIn,
        user: reader.user,
        isLoaded: true,
        isLoading: false,
        csrfToken: null,
        setUser: (user) => setReader({ signedIn: user !== null, user }),
        updateUser: (user) => setReader({ signedIn: true, user }),
        login: () => setReader((held) => ({ ...held, signedIn: true })),
        logout: () => setReader((held) => ({ ...held, signedIn: false })),
        updateLang: vi.fn(),
        refreshToken: vi.fn(),
        getCsrfToken: vi.fn(),
        setResetFavCallback: vi.fn(),
    };
    return <AuthContext.Provider value={value}>{children}</AuthContext.Provider>;
};

const makeBook = (id: number, title: string): Book => ({
    id,
    title,
    authors: [{ id: 7, full_name: 'Агата Кристи' }],
    series: [],
    genres: [],
    annotation: '',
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
});

/** Where the router stands, as the address bar would show it. */
const Where: React.FC = () => {
    const { pathname, search, hash } = useLocation();
    return (
        <output data-testid="where">
            {pathname}
            {search}
            {hash}
        </output>
    );
};

const renderAt = (path: string, reader = SIGNED_OUT) =>
    render(
        <MemoryRouter initialEntries={[path]}>
            <Session reader={reader}>
                <Where />
                <AppWrapper />
            </Session>
        </MemoryRouter>,
    );

const where = () => screen.getByTestId('where').textContent;

/** Signs in on the real form. */
const signIn = async () => {
    await userEvent.type(await screen.findByLabelText('username'), 'reader');
    await userEvent.type(screen.getByLabelText('password'), 'secret{Enter}');
};

describe('the way back after login', () => {
    beforeEach(() => {
        vi.clearAllMocks();
        listBooks.mockResolvedValue({ books: [makeBook(42, 'Мышеловка')], length: 1 });
        login.mockResolvedValue(account);
    });

    it('a logged-out visit to a book page goes to login and comes back after it', async () => {
        renderAt('/books/book/42');

        // Sent to the login screen, which remembers where the visitor was going.
        expect(await screen.findByLabelText('username')).toBeInTheDocument();
        expect(where()).toBe('/login?next=%2Fbooks%2Fbook%2F42');
        expect(listBooks).not.toHaveBeenCalled();

        await signIn();

        // Back to the book — not to the catalogue's first page.
        expect(await screen.findByRole('heading', { name: 'Мышеловка' })).toBeInTheDocument();
        expect(where()).toBe('/books/book/42');
        expect(listBooks).toHaveBeenCalledWith(expect.objectContaining({ book_id: '42' }));
        expect(login).toHaveBeenCalledWith({ username: 'reader', password: 'secret' });
    });

    it('keeps the whole address: its search and its anchor', async () => {
        renderAt('/search?q=a%20b&page=3#found');

        expect(await screen.findByLabelText('username')).toBeInTheDocument();
        expect(where()).toBe(`/login?next=${encodeURIComponent('/search?q=a%20b&page=3#found')}`);

        await signIn();

        expect(await screen.findByRole('heading', { name: 'Мышеловка' })).toBeInTheDocument();
        expect(where()).toBe('/search?q=a%20b&page=3#found');
    });

    it('asks for the address again when the password is wrong', async () => {
        login.mockRejectedValueOnce(
            new ApiError('forbidden', 403, { body: { message: 'bad_credentials' } }),
        );
        renderAt('/books/book/42');
        expect(await screen.findByLabelText('username')).toBeInTheDocument();

        await signIn();
        expect(await screen.findByRole('alert')).toBeInTheDocument();

        // The address outlives a failed attempt: it is in the address bar.
        expect(where()).toBe('/login?next=%2Fbooks%2Fbook%2F42');
        expect(listBooks).not.toHaveBeenCalled();

        await userEvent.clear(screen.getByLabelText('password'));
        await userEvent.type(screen.getByLabelText('password'), 'secret{Enter}');

        expect(await screen.findByRole('heading', { name: 'Мышеловка' })).toBeInTheDocument();
        expect(where()).toBe('/books/book/42');
        expect(login).toHaveBeenCalledTimes(2);
    });

    it('takes a signed-in reader who opens a login address on to the book it names', async () => {
        renderAt(`/login?next=${encodeURIComponent('/books/book/42')}`, SIGNED_IN);

        expect(await screen.findByRole('heading', { name: 'Мышеловка' })).toBeInTheDocument();
        expect(where()).toBe('/books/book/42');
        expect(screen.queryByLabelText('username')).toBeNull();
    });

    it('takes a signed-in reader from the plain login address to the catalogue', async () => {
        renderAt('/login', SIGNED_IN);

        expect(await screen.findByRole('heading', { name: 'Мышеловка' })).toBeInTheDocument();
        expect(where()).toBe('/books/page/1');
    });

    it.each([
        '//evil.example',
        'https://evil.example',
        '/\\evil.example',
        'javascript:alert(1)',
        '',
    ])('never follows next=%s off the site', async (next) => {
        renderAt(`/login?next=${encodeURIComponent(next)}`, SIGNED_IN);

        // The catalogue's first page, where the plain login address goes.
        expect(await screen.findByRole('heading', { name: 'Мышеловка' })).toBeInTheDocument();
        expect(where()).toBe('/books/page/1');
    });
});
