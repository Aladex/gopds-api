import { existsSync, readFileSync } from 'node:fs';
import { dirname, join, resolve } from 'node:path';
import { fileURLToPath } from 'node:url';

// The site answers every page with a Content-Security-Policy whose script-src
// is 'self' and nothing else. That is the second barrier behind the reader,
// which puts a book's own HTML on the page: a script or an event handler that
// arrived inside a book is refused by the browser. The same policy refuses the
// entry document its own inline code, so a <script> there has to be a file.
//
// A script that silently never runs leaves a page that looks loaded and does
// nothing, and only reading the document sees it before a reader does.

const here = dirname(fileURLToPath(import.meta.url));
const frontendRoot = resolve(here, '../..');
const read = (path: string) => readFileSync(resolve(frontendRoot, path), 'utf8');

/** Every script element of the document that carries code of its own. */
const inlineScripts = (doc: Document): string[] =>
    Array.from(doc.querySelectorAll('script'))
        .filter((script) => !script.hasAttribute('src') || (script.textContent ?? '').trim() !== '')
        .map((script) => `script without src: ${script.outerHTML.slice(0, 80)}`);

/** Every inline event handler attribute, which is script under another name. */
const inlineHandlers = (doc: Document): string[] =>
    Array.from(doc.querySelectorAll('*')).flatMap((element) =>
        Array.from(element.attributes)
            .filter((attr) => /^on/i.test(attr.name))
            .map(
                (attr) =>
                    `${element.tagName.toLowerCase()} ${attr.name}="${attr.value.slice(0, 60)}"`,
            ),
    );

const parse = (html: string): Document => new DOMParser().parseFromString(html, 'text/html');

const scriptSources = (doc: Document): (string | null)[] =>
    Array.from(doc.querySelectorAll('script[src]')).map((script) => script.getAttribute('src'));

describe('the entry document under script-src self', () => {
    it('has no script the policy would refuse', () => {
        const doc = parse(read('index.html'));
        expect([...inlineScripts(doc), ...inlineHandlers(doc)]).toEqual([]);
    });

    it('names the boot script, and the file is there for the build to serve', () => {
        expect(scriptSources(parse(read('index.html')))).toContain('/boot.js');
        expect(existsSync(join(frontendRoot, 'public', 'boot.js'))).toBe(true);
    });

    it('runs the boot script before the first paint, as a blocking classic script', () => {
        // The boot script hides the document until the app has started. Deferred
        // and module scripts run after parsing, which lets the reader see the
        // page for a moment first, hidden again a moment later.
        const boot = parse(read('index.html')).querySelector('script[src="/boot.js"]');
        expect(boot).not.toBeNull();
        expect(boot!.hasAttribute('type')).toBe(false);
        expect(boot!.hasAttribute('defer')).toBe(false);
        expect(boot!.hasAttribute('async')).toBe(false);
    });

    it('keeps the startup behaviour the inline scripts had in the boot file', () => {
        const boot = read('public/boot.js');
        expect(boot).toMatch(/documentElement\.className\s*=\s*'no-js'/);
        expect(boot).toMatch(/documentElement\.className\s*=\s*'js loaded'/);
        expect(boot).toMatch(/fetch\('\/api\/csrf-token'/);
    });

    it('has no script the policy would refuse once built', () => {
        // `yarn build` writes build/, which the Go binary embeds. Before a build
        // there is nothing to read, and `make frontend-placeholder` puts a page
        // there that is only a stand-in; in both cases the source above is what
        // was checked.
        const built = join(frontendRoot, 'build', 'index.html');
        if (!existsSync(built)) {
            return;
        }
        const html = readFileSync(built, 'utf8');
        if (html.includes('gopds development placeholder')) {
            return;
        }
        const doc = parse(html);
        expect([...inlineScripts(doc), ...inlineHandlers(doc)]).toEqual([]);
        expect(scriptSources(doc)).toContain('/boot.js');
    });
});
