/**
 * The password minimum, in characters, wherever a new one is set. The backend
 * counts characters too, through models.PasswordTooShort; the two must agree.
 */
export const MIN_PASSWORD_LENGTH = 8;

/**
 * passwordTooShort counts characters, not UTF-16 units: a password outside
 * the basic plane is two units per character, and string length alone would
 * let four emoji through where the server would refuse them.
 */
export function passwordTooShort(password: string): boolean {
    return [...password].length < MIN_PASSWORD_LENGTH;
}
