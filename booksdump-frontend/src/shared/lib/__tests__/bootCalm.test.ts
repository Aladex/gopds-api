import { readFileSync } from 'node:fs';
import { resolve } from 'node:path';

const BOOT = readFileSync(resolve(__dirname, '../../../../public/boot.js'), 'utf8');
const originalMatchMedia = window.matchMedia;
const originalUserAgent = navigator.userAgent;

function media(update: 'fast' | 'slow' | 'none' = 'fast') {
    window.matchMedia = ((query: string) => ({
        matches: query === `(update: ${update})`,
        media: query,
        addEventListener: vi.fn(),
        removeEventListener: vi.fn(),
    })) as unknown as typeof window.matchMedia;
}

function userAgent(value: string) {
    Object.defineProperty(navigator, 'userAgent', { configurable: true, value });
}

function boot() {
    window.eval(BOOT);
}

beforeEach(() => {
    window.localStorage.clear();
    document.documentElement.removeAttribute('data-calm');
    media();
    userAgent('Mozilla/5.0 (X11; Linux x86_64) Chrome/140.0.0.0 Safari/537.36');
    vi.stubGlobal(
        'fetch',
        vi.fn(() => new Promise(() => {})),
    );
});

afterEach(() => {
    vi.unstubAllGlobals();
    vi.restoreAllMocks();
    window.matchMedia = originalMatchMedia;
    userAgent(originalUserAgent);
    document.documentElement.removeAttribute('data-calm');
});

describe('the startup calm decision', () => {
    it.each(['slow', 'none'] as const)('turns on for an update: %s screen', (update) => {
        media(update);
        boot();
        expect(document.documentElement).toHaveAttribute('data-calm');
    });

    it('stays off for an ordinary fast screen', () => {
        boot();
        expect(document.documentElement).not.toHaveAttribute('data-calm');
    });

    it.each([
        'PocketBook 740',
        'Mozilla/5.0 (X11; U; Linux armv7l) AppleWebKit/534.34 Kindle/3.0',
        'Kobo eReader',
        'Tolino Vision 6',
        'reMarkable 2.0',
        'Onyx Boox Note Air',
        'BOOX Leaf 2',
    ])('recognises an e-reader user agent: %s', (agent) => {
        userAgent(agent);
        boot();
        expect(document.documentElement).toHaveAttribute('data-calm');
    });

    it.each([
        'Mozilla/5.0 (Linux; Android 9; KFMAWI) AppleWebKit/537.36 Silk/120.0 Safari/537.36',
        'Mozilla/5.0 (Linux; Android 9; Kindle Fire) AppleWebKit/537.36',
    ])('does not mistake a colour Kindle Fire for an e-reader: %s', (agent) => {
        userAgent(agent);
        boot();
        expect(document.documentElement).not.toHaveAttribute('data-calm');
    });

    it('lets a stored on choice win over an ordinary screen', () => {
        window.localStorage.setItem('calm', 'on');
        boot();
        expect(document.documentElement).toHaveAttribute('data-calm');
    });

    it('lets a stored off choice win over detection', () => {
        media('none');
        userAgent('BOOX Leaf 2');
        window.localStorage.setItem('calm', 'off');
        boot();
        expect(document.documentElement).not.toHaveAttribute('data-calm');
    });

    it('treats a throwing storage as no choice', () => {
        vi.spyOn(Storage.prototype, 'getItem').mockImplementation(() => {
            throw new DOMException('denied', 'SecurityError');
        });
        boot();
        expect(document.documentElement).not.toHaveAttribute('data-calm');
    });

    it('uses the remembered positive model answer on the next visit', () => {
        window.localStorage.setItem('calm-model', 'on');
        boot();
        expect(document.documentElement).toHaveAttribute('data-calm');
    });

    it('keeps the stored off choice above the remembered model answer', () => {
        window.localStorage.setItem('calm-model', 'on');
        window.localStorage.setItem('calm', 'off');
        boot();
        expect(document.documentElement).not.toHaveAttribute('data-calm');
    });
});
