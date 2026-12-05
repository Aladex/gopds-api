import { MIN_PASSWORD_LENGTH, passwordTooShort } from '@/shared/lib/passwordPolicy';

describe('passwordTooShort', () => {
    it('counts characters, not UTF-16 units', () => {
        // Four emoji are four characters and eight UTF-16 units; string length
        // alone would let them through.
        expect('🙂🙂🙂🙂'.length).toBe(8);
        expect(passwordTooShort('🙂🙂🙂🙂')).toBe(true);
        expect(passwordTooShort('🙂🙂🙂🙂🙂🙂🙂🙂')).toBe(false);
    });

    it('holds the line at eight characters', () => {
        expect(passwordTooShort('seven77')).toBe(true);
        expect(passwordTooShort('abcd1234')).toBe(false);
        expect(passwordTooShort('пароль12')).toBe(false);
        expect(passwordTooShort('паро')).toBe(true);
    });

    it('counts the spaces someone typed', () => {
        expect(passwordTooShort('  abcdef  ')).toBe(false);
    });

    it('matches the minimum the backend enforces', () => {
        expect(MIN_PASSWORD_LENGTH).toBe(8);
    });
});
