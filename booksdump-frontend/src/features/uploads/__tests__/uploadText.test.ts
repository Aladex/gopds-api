import { ago } from '@/features/uploads/uploadText';

describe('ago', () => {
    it('says «just now» for the last minute rather than counting seconds', () => {
        expect(ago(new Date(Date.now() - 10_000).toISOString(), 'ru')).toBe('только что');
        expect(ago(new Date(Date.now() - 10_000).toISOString(), 'en')).toBe('just now');
    });

    it('counts the time past that', () => {
        expect(ago(new Date(Date.now() - 2 * 60 * 60 * 1000).toISOString(), 'ru')).toBe(
            '2 часа назад',
        );
        expect(ago(new Date(Date.now() - 5 * 60 * 1000).toISOString(), 'en')).toBe('5 minutes ago');
    });
});
