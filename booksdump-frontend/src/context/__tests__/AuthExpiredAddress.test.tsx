import { act, render } from '@testing-library/react';
import { useEffect } from 'react';
import { createMemoryRouter, Outlet, RouterProvider } from 'react-router';

import { http } from '@/api/http';
import { AuthProvider, useAuth } from '@/context/AuthContext';
import { safeNext } from '@/features/auth/nextAddress';

/*
 * A session that dies under a reader sends them to the login screen. The
 * address they were on goes along, as PrivateRoute sends it, so that the
 * sign-in brings them back: a tab left open overnight and a book's title
 * clicked the next morning.
 *
 * The real stack — AuthProvider, the HTTP transport and the router — with only
 * fetch stood in for. A 401 that survives the transport's refresh-and-replay
 * is the confirmed expiration; the context's own refreshToken() is the other
 * road out.
 */

const liveUser = {
    username: 'reader',
    first_name: '',
    last_name: '',
    is_superuser: false,
};

const json = (body: unknown, status = 200) =>
    new Response(JSON.stringify(body), {
        status,
        headers: { 'Content-Type': 'application/json' },
    });

// Observed from inside the tree.
const signedIn: boolean[] = [];
let refreshTokenFn: () => Promise<boolean> = async () => true;

const Probe = () => {
    const auth = useAuth();
    useEffect(() => {
        signedIn.push(auth.isAuthenticated);
    });
    useEffect(() => {
        refreshTokenFn = auth.refreshToken;
    }, [auth.refreshToken]);
    return null;
};

// Where the router went, as the address bar would show it.
let navigations: string[] = [];
const realFetch = globalThis.fetch;

// settle drains the microtask queue: init, refresh and replay are all promise
// chains, and none of them needs a real timer.
const settle = async () => {
    await act(async () => {
        for (let i = 0; i < 60; i++) {
            await Promise.resolve();
        }
    });
};

/** The application at an address, signed in, as a reload finds it. */
const renderSignedInAt = async (path: string) => {
    navigations = [];
    signedIn.length = 0;
    // Behind the application's BrowserRouter the router's address is the
    // browser's; a memory router does not touch it, so it is set by hand.
    window.history.replaceState({}, '', path);
    const router = createMemoryRouter(
        [
            {
                path: '/',
                element: (
                    <AuthProvider>
                        <Probe />
                        <Outlet />
                    </AuthProvider>
                ),
                children: [
                    { path: 'books/book/:id', element: null },
                    { path: 'search', element: null },
                    { path: 'login', element: null },
                ],
            },
        ],
        { initialEntries: [path] },
    );
    router.subscribe((state) => navigations.push(state.location.pathname + state.location.search));
    render(<RouterProvider router={router} />);
    await settle();
    expect(signedIn.at(-1)).toBe(true);
};

/** Everything the stand answers: the session is gone, and stays gone. */
const answerSessionGone = () => {
    globalThis.fetch = vi.fn(async (input: RequestInfo | URL) => {
        const url = String(input);
        if (url.endsWith('/api/init')) {
            return json({ csrf_token: 'csrf', user: liveUser });
        }
        return new Response(null, { status: 401 });
    }) as unknown as typeof fetch;
};

beforeEach(() => {
    answerSessionGone();
});

afterEach(() => {
    globalThis.fetch = realFetch;
});

it('a reader on a book’s page whose refresh fails is sent to login with the address', async () => {
    await renderSignedInAt('/books/book/42');

    // The page asks the server for the book; the session has died.
    await act(async () => {
        await http.get('/books/list').catch(() => undefined);
    });
    await settle();

    expect(signedIn.at(-1)).toBe(false);
    expect(navigations).toEqual(['/login?next=%2Fbooks%2Fbook%2F42']);
});

it('the address it carries is the one the sign-in hands back', async () => {
    await renderSignedInAt('/books/book/42');

    await act(async () => {
        await http.get('/books/list').catch(() => undefined);
    });
    await settle();

    const next = new URL(navigations[0], 'https://booksdump.test').searchParams.get('next');
    expect(safeNext(next)).toBe('/books/book/42');
});

it('keeps the search and the anchor of the address', async () => {
    await renderSignedInAt('/search?q=a%20b&page=3#found');

    await act(async () => {
        await http.get('/books/list').catch(() => undefined);
    });
    await settle();

    expect(navigations).toEqual([
        `/login?next=${encodeURIComponent('/search?q=a%20b&page=3#found')}`,
    ]);
});

it('a refused refresh through the context itself does the same', async () => {
    await renderSignedInAt('/books/book/42');

    let refreshed = true;
    await act(async () => {
        refreshed = await refreshTokenFn();
    });
    await settle();

    expect(refreshed).toBe(false);
    expect(signedIn.at(-1)).toBe(false);
    expect(navigations).toEqual(['/login?next=%2Fbooks%2Fbook%2F42']);
});
