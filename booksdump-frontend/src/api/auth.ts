import { http, request } from '@/api/http';

/**
 * Authentication and account endpoints.
 *
 * Session refresh is not exposed here as something callers drive: the transport
 * already refreshes once on a 401 and replays the request. A component that
 * refreshed as well would spend two round trips proving the same thing.
 */

/**
 * User is the shape GET /books/self-user and GET /init return. It used to be
 * declared inside AuthContext; it lives here so every consumer shares one
 * definition instead of restating a compatible-looking one.
 */
export interface User {
    username: string;
    first_name: string;
    last_name: string;
    is_superuser: boolean;
    /** May moderate uploads: the moderator flag, or a superuser. */
    is_moderator?: boolean;
    books_lang?: string;
    /** The locale the interface speaks; unrelated to which books are shown. */
    interface_lang?: string;
    have_favs?: boolean;
    date_joined?: string;
    /** The reader's Send-to-Kindle address; empty until they give one. */
    kindle_email?: string;
    /**
     * The address their books are mailed from, which they put on Amazon's
     * approved list. Theirs alone, and it never changes.
     */
    kindle_sender?: string;
    /** Whether the book card shows each send button. Shown unless false. */
    show_kindle_button?: boolean;
    show_telegram_button?: boolean;
}

/** InitResponse is the bootstrap payload the app reads on start. */
export interface InitResponse {
    csrf_token?: string;
    user?: User | null;
}

export interface LoginRequest {
    username: string;
    password: string;
}

export interface RegisterRequest {
    username: string;
    password: string;
    email: string;
    invite: string;
}

export interface ChangePasswordRequest {
    token: string;
    password: string;
}

export interface CsrfTokenResponse {
    csrf_token: string;
}

/** login exchanges credentials for the session cookies the backend sets. */
export const login = (credentials: LoginRequest) => http.post<User>('/login', credentials);

export const logout = () => http.get<void>('/logout');

/** dropSessions invalidates every session the current user holds. */
export const dropSessions = () => http.get<void>('/drop-sessions');

export const register = (payload: RegisterRequest) => http.post<unknown>('/register', payload);

/**
 * ActivationSent is the answer to a resend that went out: the address it went
 * to, masked the way the login answer masks it (a***@gmail.com).
 */
export interface ActivationSent {
    message: 'activation_sent';
    email: string;
}

/**
 * resendActivation mails a fresh activation link to an unconfirmed account.
 * It takes the same credentials as login: the password proves the mailbox is
 * the caller's own. Refusals arrive as an ApiError: 403 for wrong credentials,
 * 409 `already_active`, 429 with `limit` ("minute" or "day") and `retry_after`
 * seconds.
 */
export const resendActivation = (credentials: LoginRequest) =>
    http.post<ActivationSent>('/activation/resend', credentials);

/** activate confirms a registration or password-reset token. */
export const activate = (token: string) => http.post<unknown>('/token', { token });

/** requestPasswordChange sends the reset email. */
export const requestPasswordChange = (email: string) =>
    http.post<unknown>('/change-request', { email });

export const changePassword = (payload: ChangePasswordRequest) =>
    http.post<unknown>('/change-password', payload);

export const getCsrfToken = () => http.get<CsrfTokenResponse>('/csrf-token');

export const getCurrentUser = () => http.get<User>('/books/self-user');

export const updateCurrentUser = (payload: Partial<User> & Record<string, unknown>) =>
    http.post<User>('/books/change-me', payload);

/** getInit returns the bootstrap payload the app reads on start. */
export const getInit = () => http.get<InitResponse>('/init');

/**
 * refreshSession asks the backend to rotate the session. Nothing in the app
 * drives it directly: the transport refreshes once on a 401 and replays, and
 * the socket's liveness probe uses the read-only self-user endpoint instead.
 */
export const refreshSession = () =>
    request<void>('/refresh-token', { method: 'POST', skipRefresh: true });
