import { act, render, screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';

import CalmChoice from '@/shared/layout/CalmChoice';
import CalmToggle from '@/shared/layout/CalmToggle';

const translation = { t: (key: string) => key };
vi.mock('react-i18next', () => ({ useTranslation: () => translation }));

beforeEach(() => {
    window.localStorage.clear();
    document.documentElement.removeAttribute('data-calm');
});

afterEach(() => {
    document.documentElement.removeAttribute('data-calm');
});

describe('CalmToggle', () => {
    it('stores and applies the public switch in both directions without a reload', async () => {
        render(<CalmToggle />);
        const button = screen.getByRole('button', { name: 'noAnimation' });
        expect(button).toHaveAttribute('aria-pressed', 'false');
        expect(button).toHaveClass('text-muted-foreground');
        expect(button).not.toHaveClass('border');

        await userEvent.click(button);
        expect(button).toHaveAttribute('aria-pressed', 'true');
        expect(button).toHaveClass('bg-accent', 'font-medium', 'text-accent-foreground');
        expect(document.documentElement).toHaveAttribute('data-calm');
        expect(window.localStorage.getItem('calm')).toBe('on');

        await userEvent.click(button);
        expect(button).toHaveAttribute('aria-pressed', 'false');
        expect(document.documentElement).not.toHaveAttribute('data-calm');
        expect(window.localStorage.getItem('calm')).toBe('off');
    });

    it('follows choice changes from another tab in both directions', async () => {
        render(<CalmToggle />);
        const button = screen.getByRole('button', { name: 'noAnimation' });
        await userEvent.click(button);
        expect(button).toHaveAttribute('aria-pressed', 'true');

        act(() => {
            window.localStorage.setItem('calm', 'off');
            window.dispatchEvent(
                new StorageEvent('storage', { key: 'calm', oldValue: 'on', newValue: 'off' }),
            );
        });
        expect(button).toHaveAttribute('aria-pressed', 'false');
        expect(document.documentElement).not.toHaveAttribute('data-calm');

        act(() => {
            window.localStorage.setItem('calm', 'on');
            window.dispatchEvent(
                new StorageEvent('storage', { key: 'calm', oldValue: 'off', newValue: 'on' }),
            );
        });
        expect(button).toHaveAttribute('aria-pressed', 'true');
        expect(document.documentElement).toHaveAttribute('data-calm');
    });

    it('changes nothing when another tab removes the choice key', async () => {
        render(<CalmToggle />);
        const button = screen.getByRole('button', { name: 'noAnimation' });
        await userEvent.click(button);
        expect(button).toHaveAttribute('aria-pressed', 'true');

        act(() => {
            window.localStorage.removeItem('calm');
            window.dispatchEvent(
                new StorageEvent('storage', { key: 'calm', oldValue: 'on', newValue: null }),
            );
        });

        expect(button).toHaveAttribute('aria-pressed', 'true');
        expect(document.documentElement).toHaveAttribute('data-calm');
    });
});

describe('CalmChoice', () => {
    it('offers animation on and off as the profile pair', async () => {
        render(<CalmChoice />);
        const group = screen.getByRole('group', { name: 'animation' });
        const on = screen.getByRole('button', { name: 'animationOn' });
        const off = screen.getByRole('button', { name: 'animationOff' });
        expect(group).toContainElement(on);
        expect(group).toContainElement(off);
        expect(on).toHaveAttribute('aria-pressed', 'true');

        await userEvent.click(off);
        expect(off).toHaveAttribute('aria-pressed', 'true');
        expect(on).toHaveAttribute('aria-pressed', 'false');
        expect(window.localStorage.getItem('calm')).toBe('on');

        await userEvent.click(on);
        expect(on).toHaveAttribute('aria-pressed', 'true');
        expect(window.localStorage.getItem('calm')).toBe('off');
    });
});
