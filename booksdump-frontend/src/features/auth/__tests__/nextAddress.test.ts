/*
 * Where a logged-out visitor was going, and the way back there once they have
 * signed in. The address travels in the login address's own query, as
 * anything a visitor can write — so only a path on this site is honoured,
 * and everything else lands on the catalogue's first page.
 */

import { loginAddress, safeNext, START_PATH } from '@/features/auth/nextAddress';

describe('safeNext', () => {
    it.each([
        ['/books/book/42', '/books/book/42'],
        ['/search?q=a%20b', '/search?q=a%20b'],
        ['/books/page/3#new', '/books/page/3#new'],
        [null, START_PATH],
        ['', START_PATH],
        ['//evil.example', START_PATH],
        ['https://evil.example', START_PATH],
        ['/\\evil.example', START_PATH],
        ['javascript:alert(1)', START_PATH],
        // The root only redirects onward; the catalogue is where it goes.
        ['/', START_PATH],
    ])('safeNext(%s) → %s', (raw, want) => expect(safeNext(raw)).toBe(want));

    it.each([
        // Two slashes name a host, and so does a backslash wherever a slash
        // would be, or a tab or a newline, which the URL parser lifts out.
        ['http://evil.example'],
        ['HTTPS://evil.example/books'],
        ['///evil.example'],
        ['\\\\evil.example'],
        ['/\t/evil.example'],
        ['/\n/evil.example'],
        [' //evil.example'],
        ['javascript:'],
        ['data:text/html,<script>alert(1)</script>'],
        ['mailto:someone@evil.example'],
        ['blob:https://evil.example/1'],
        // Not a path at all: wherever the login page itself happens to be.
        ['#top'],
        ['?next=//evil.example'],
        ['books/page/1'],
        // Nothing to come back to: the login screen leads out by itself.
        ['/login'],
        ['/login/'],
        ['/login?next=%2Fbooks%2Fbook%2F42'],
        ['/login#form'],
    ])('lands on the catalogue for %s', (raw) => {
        expect(safeNext(raw)).toBe(START_PATH);
    });

    it('never hands back anything that resolves off the site', () => {
        const site = 'https://booksdump.test';
        const hostile = [
            '//evil.example',
            '//evil.example/books',
            '/\\evil.example',
            '/\\\\evil.example',
            '/\t/evil.example',
            ' /evil.example',
            'https://evil.example',
            'javascript:alert(1)',
            ' \t//evil.example',
            '/books/book/42',
            '/search?q=a%20b',
        ];
        for (const raw of hostile) {
            const next = safeNext(raw);
            expect(new URL(next, site).origin).toBe(site);
        }
    });
});

describe('loginAddress', () => {
    it.each([
        ['/books/book/42', '', '/login?next=%2Fbooks%2Fbook%2F42'],
        ['/search', '?q=a%20b', '/login?next=%2Fsearch%3Fq%3Da%2520b'],
        ['/requests/mine', '?tab=x', '/login?next=%2Frequests%2Fmine%3Ftab%3Dx'],
        ['/books/page/22000', '', '/login?next=%2Fbooks%2Fpage%2F22000'],
    ])('carries %s%s to the login screen', (pathname, search, want) => {
        expect(loginAddress({ pathname, search })).toBe(want);
    });

    it('carries an anchor with the address', () => {
        // A merged request points at the row it joined; that is part of where
        // the visitor was going.
        expect(loginAddress({ pathname: '/requests/mine', search: '', hash: '#request-ap' })).toBe(
            '/login?next=%2Frequests%2Fmine%23request-ap',
        );
    });

    it('is the plain login screen where there is nothing to come back to', () => {
        expect(loginAddress({ pathname: '/', search: '' })).toBe('/login');
        expect(loginAddress({ pathname: '/', search: '?profile=telegram' })).toBe('/login');
        expect(loginAddress({ pathname: '/login', search: '' })).toBe('/login');
        expect(
            loginAddress({ pathname: '/login', search: '?next=%2Fbooks%2Fbook%2F42' }),
        ).toBe('/login');
    });

    it.each([
        ['/books/book/42', '', ''],
        ['/search', '?q=a%20b', ''],
        ['/requests/mine', '?tab=x', '#request-ap'],
    ])('round-trips %s%s%s through safeNext', (pathname, search, hash) => {
        // What the login screen reads back is one URLSearchParams decoding
        // away from what was written.
        const next = new URL(loginAddress({ pathname, search, hash }), 'https://booksdump.test')
            .searchParams.get('next');

        expect(safeNext(next)).toBe(pathname + search + hash);
    });
});
