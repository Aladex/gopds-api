/**
 * Where a logged-out visitor was going, and the way back there once they have
 * signed in.
 *
 * A private address opened by a logged-out visitor — a book's page from a
 * mail, a search someone shared — sends them to the login screen, which used
 * to forget where they were going: after signing in they stood on the
 * catalogue's first page, and the address was lost. So the address now
 * travels in the login address's own query («next»), and is read back after
 * the sign-in.
 *
 * It travels as anything a visitor can write, so it is read with care: only
 * an address on this site is honoured, and everything else — another site,
 * spelled plainly or as two slashes or with a backslash, a script, an empty
 * word — lands on the catalogue's first page.
 */

/** Where the reader lands when there is no address to come back to. */
export const START_PATH = '/books/page/1';

const LOGIN_PATH = '/login';

/**
 * A path on this site starts with one slash. Not two, which name a host; and
 * not a backslash after the first, which browsers read as a second slash.
 * This is the cheap half of the check — the URL parser below is the one that
 * knows every spelling that changes the host.
 */
const SITE_PATH = /^\/[^/\\]/;

/**
 * A stand-in origin to parse against. It is never a real address: what is
 * asked of the parser is only whether the address still resolves to the same
 * host it was resolved against.
 */
const STAND_IN_ORIGIN = 'http://same-site.invalid';

/** Whether a pathname is the login screen itself. */
const isLoginPath = (pathname: string): boolean =>
    pathname === LOGIN_PATH || pathname.startsWith(`${LOGIN_PATH}/`);

/**
 * safeNext is the address to go to after signing in: the one the login screen
 * was given, when it is a path on this site; the catalogue's first page for
 * everything else, and for no address at all.
 *
 * The URL parser does the work because its rules are the browser's: it lifts
 * tabs and newlines out, reads a backslash as a slash, and takes a scheme as
 * a scheme. A pattern written by hand would be a list of the spellings its
 * author happened to know. The login screen is refused too: there is nothing
 * on it to come back to, and it leads out by itself.
 */
export function safeNext(raw: string | null): string {
    if (raw === null || !SITE_PATH.test(raw)) {
        return START_PATH;
    }
    try {
        const parsed = new URL(raw, STAND_IN_ORIGIN);
        if (parsed.origin !== STAND_IN_ORIGIN || isLoginPath(parsed.pathname)) {
            return START_PATH;
        }
    } catch {
        return START_PATH;
    }
    // The address as it was written, not as the parser would spell it: the
    // router takes a path, and a per-cent re-encoding of a search is a
    // different search.
    return raw;
}

/**
 * loginAddress is where a logged-out visitor is sent from a private address:
 * the login screen, carrying that address so that the sign-in can bring them
 * back — the path, the search and the anchor alike.
 *
 * For the site's root and for the login screen's own addresses it is the
 * plain login screen: the root only redirects onward, and a login address has
 * nothing on it to return to.
 */
export function loginAddress(location: { pathname: string; search: string; hash?: string }): string {
    if (location.pathname === '/' || isLoginPath(location.pathname)) {
        return LOGIN_PATH;
    }
    const next = location.pathname + location.search + (location.hash ?? '');
    return `${LOGIN_PATH}?${new URLSearchParams({ next })}`;
}
