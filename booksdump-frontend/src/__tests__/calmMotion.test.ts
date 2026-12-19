import { readFileSync } from 'node:fs';
import { resolve } from 'node:path';

const css = readFileSync(resolve(__dirname, '../index.css'), 'utf8');

describe('calm motion stylesheet', () => {
    it('removes animation and transition from elements and pseudo-elements', () => {
        const rule =
            /html\[data-calm\]\s+\*,\s*html\[data-calm\]\s+\*::before,\s*html\[data-calm\]\s+\*::after\s*\{([^}]+)\}/.exec(
                css,
            );
        expect(rule).not.toBeNull();
        expect(rule![1]).toMatch(/animation:\s*none\s*!important/);
        expect(rule![1]).toMatch(/transition:\s*none\s*!important/);
    });

    it('keeps the room grain still and has no grain keyframes', () => {
        const grain = /\.room-grain\s*\{([^}]+)\}/.exec(css);
        expect(grain).not.toBeNull();
        expect(grain![1]).toContain('background-image:');
        expect(grain![1]).not.toContain('animation:');
        expect(css).not.toContain('@keyframes room-grain');
    });

    it('reserves corner-control space only on phones and short windows', () => {
        const media =
            /@media \(max-width: 520px\), \(max-height: 600px\) \{\s*\.auth-room \{([^}]+)\}/.exec(
                css,
            );
        expect(media).not.toBeNull();
        expect(media![1]).toContain('padding-top: 4rem');
    });

    it('leaves static loading marks visible', () => {
        expect(css).toContain('@keyframes progress-slide');
        expect(css).toContain('@keyframes dot-hop');
    });
});
