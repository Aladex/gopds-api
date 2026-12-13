import { render, screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { MemoryRouter } from 'react-router';

import Login from '@/features/auth/Login';
import { IDIOT_LINE, TAGLINES } from '@/features/auth/leprosorium';
import * as authApi from '@/api/auth';
import { ApiError } from '@/api/errors';

// t must keep a stable identity across renders: a mock that returns a fresh
// function every call spins any component with an effect keyed on t.
// Interpolated values are kept visible so a test can see which address a
// message names.
const translate = (key: string, options?: { email?: string }) =>
    options?.email !== undefined ? `${key} ${options.email}` : key;
// i18n as well as t: the tagline under the title picks its language from
// it, so a stub with only a translator leaves it undefined.
const translation = { t: translate, i18n: { language: 'ru' } };
vi.mock('react-i18next', () => ({ useTranslation: () => translation }));

// The corner language toggle reaches for the account context and is not what
// these screens are under test for; it has tests of its own.
vi.mock('@/shared/layout/InterfaceLanguageToggle', () => ({ default: () => null }));

// The router is real — the card renders a Link — but where the screen sends the
// reader is the assertion, so only useNavigate is stood in for.
const navigate = vi.fn();
vi.mock('react-router', async () => {
    const actual = await vi.importActual<typeof import('react-router')>('react-router');
    return { ...actual, useNavigate: () => navigate };
});

const auth = { setUser: vi.fn(), isAuthenticated: false, isLoaded: true };
vi.mock('@/context/AuthContext', () => ({ useAuth: () => auth }));

vi.mock('@/api/auth', () => ({ login: vi.fn(), resendActivation: vi.fn() }));
const login = vi.mocked(authApi.login);
const resendActivation = vi.mocked(authApi.resendActivation);

const account = {
    username: 'reader',
    first_name: 'Ada',
    last_name: 'Lovelace',
    is_superuser: false,
    books_lang: 'ru',
    have_favs: true,
};

function renderLogin(path = '/login') {
    return render(
        <MemoryRouter initialEntries={[path]}>
            <Login />
        </MemoryRouter>,
    );
}

beforeEach(() => {
    vi.clearAllMocks();
    auth.isAuthenticated = false;
    auth.isLoaded = true;
    login.mockResolvedValue(account);
    resendActivation.mockResolvedValue({ message: 'activation_sent', email: 'r***@example.com' });
});

describe('Login form wiring', () => {
    it('names its fields the way a password manager expects', () => {
        renderLogin();

        // Without these two tokens the browser has no idea which box holds the
        // account and which the secret, so it offers to fill neither.
        expect(screen.getByLabelText('username')).toHaveAttribute('autocomplete', 'username');
        expect(screen.getByLabelText('password')).toHaveAttribute(
            'autocomplete',
            'current-password',
        );
    });

    it('is a real form with a real submit button', () => {
        const { container } = renderLogin();

        expect(container.querySelector('form')).not.toBeNull();
        expect(screen.getByRole('button', { name: 'loginButton' })).toHaveAttribute(
            'type',
            'submit',
        );
    });

    it('submits on Enter from the username field, not only from the password', async () => {
        renderLogin();

        await userEvent.type(screen.getByLabelText('username'), 'reader');
        await userEvent.type(screen.getByLabelText('password'), 'secret');
        await userEvent.type(screen.getByLabelText('username'), '{Enter}');

        await waitFor(() =>
            expect(login).toHaveBeenCalledWith({
                username: 'reader',
                password: 'secret',
            }),
        );
    });

    it('turns fifteen exclamation marks in the login into the confession', async () => {
        renderLogin();

        await userEvent.type(screen.getByLabelText('username'), 'reader' + '!'.repeat(15));

        expect(screen.getByLabelText('username')).toHaveValue('reader' + IDIOT_LINE);
    });

    it("greets the reader with one of the blog's taglines", () => {
        renderLogin();

        const subtitle = screen.getByText((text) => text.includes('%username%'));
        expect(TAGLINES.ru).toContain(subtitle.textContent);
    });

    it('shows the way to registration next to the forgotten password', async () => {
        renderLogin();

        await userEvent.click(screen.getByRole('button', { name: 'registration' }));

        expect(navigate).toHaveBeenCalledWith('/registration');
        expect(screen.getByRole('button', { name: 'forgotPassword' })).toBeInTheDocument();
    });

    it('keeps the username field controlled', async () => {
        renderLogin();

        await userEvent.type(screen.getByLabelText('username'), 'reader');

        expect(screen.getByLabelText('username')).toHaveValue('reader');
    });
});

describe('Login validation', () => {
    it('asks for both fields instead of sending an empty request', async () => {
        renderLogin();

        await userEvent.click(screen.getByRole('button', { name: 'loginButton' }));

        expect(login).not.toHaveBeenCalled();
        expect(await screen.findByRole('alert')).toHaveTextContent('usernameAndPasswordRequired');
    });
});

describe('Login outcomes', () => {
    it('takes the signed-in reader to the book list', async () => {
        renderLogin();

        await userEvent.type(screen.getByLabelText('username'), 'reader');
        await userEvent.type(screen.getByLabelText('password'), 'secret{Enter}');

        await waitFor(() =>
            expect(auth.setUser).toHaveBeenCalledWith({
                username: 'reader',
                first_name: 'Ada',
                last_name: 'Lovelace',
                is_superuser: false,
                books_lang: 'ru',
                have_favs: true,
            }),
        );
        expect(navigate).toHaveBeenCalledWith('/books/page/1', { replace: true });
    });

    it.each([
        ['bad_credentials', 'wrongNameOrPassword'],
        ['bad password', 'wrongNameOrPassword'],
        ['something else entirely', 'loginOrPasswordIncorrect'],
    ])('explains a 403 saying %s', async (message, expected) => {
        login.mockRejectedValue(new ApiError('forbidden', 403, { body: { message } }));
        renderLogin();

        await userEvent.type(screen.getByLabelText('username'), 'reader');
        await userEvent.type(screen.getByLabelText('password'), 'secret{Enter}');

        // The message is announced, not just drawn in red: a reader who cannot
        // see the colour still has to learn the attempt failed.
        expect(await screen.findByRole('alert')).toHaveTextContent(expected);
        expect(navigate).not.toHaveBeenCalled();
    });
});

/*
 * The login screen remembers where the visitor was going — the address sits in
 * its own query — and takes them there after signing in, provided it is an
 * address on this site.
 */
describe('Login and the address it was sent from', () => {
    const next = (address: string) => `/login?next=${encodeURIComponent(address)}`;

    it('takes the signed-in reader back to that address, in place of the form', async () => {
        renderLogin(next('/books/book/42'));

        await userEvent.type(screen.getByLabelText('username'), 'reader');
        await userEvent.type(screen.getByLabelText('password'), 'secret{Enter}');

        await waitFor(() => expect(auth.setUser).toHaveBeenCalled());
        expect(navigate).toHaveBeenCalledWith('/books/book/42', { replace: true });
    });

    it('does the same for a reader who is already signed in', () => {
        auth.isAuthenticated = true;
        renderLogin(next('/search?q=a%20b'));

        expect(navigate).toHaveBeenCalledWith('/search?q=a%20b', { replace: true });
    });

    it.each(['//evil.example', 'https://evil.example', '/\\evil.example', 'javascript:alert(1)'])(
        'will not take anyone to %s',
        (address) => {
            auth.isAuthenticated = true;
            renderLogin(next(address));

            expect(navigate).toHaveBeenCalledWith('/books/page/1', { replace: true });
        },
    );
});

describe('Login for someone already signed in', () => {
    it('redirects rather than offering the form again', () => {
        auth.isAuthenticated = true;
        const { container } = renderLogin();

        expect(navigate).toHaveBeenCalledWith('/books/page/1', { replace: true });
        expect(container.querySelector('form')).toBeNull();
    });

    it('shows nothing until the session is known', () => {
        auth.isLoaded = false;
        const { container } = renderLogin();

        expect(container.querySelector('form')).toBeNull();
        expect(navigate).not.toHaveBeenCalled();
    });
});

describe('Login for an account whose address is not confirmed', () => {
    const notActive = () =>
        new ApiError('forbidden', 403, {
            body: { code: 403, message: 'user not active', email: 'r***@example.com' },
        });

    async function signInUnconfirmed() {
        login.mockRejectedValue(notActive());
        renderLogin();
        await userEvent.type(screen.getByLabelText('username'), 'reader');
        await userEvent.type(screen.getByLabelText('password'), 'secret{Enter}');
        await screen.findByRole('alert');
    }

    it('says the address is not confirmed and where the link went', async () => {
        await signInUnconfirmed();

        expect(screen.getByRole('alert')).toHaveTextContent('emailNotConfirmed r***@example.com');
        expect(screen.queryByText('userNotActive')).not.toBeInTheDocument();
        expect(screen.getByRole('button', { name: 'activationResend' })).toBeInTheDocument();
    });

    it('falls back to a sentence without the address when the server sent none', async () => {
        login.mockRejectedValue(
            new ApiError('forbidden', 403, { body: { message: 'user not active' } }),
        );
        renderLogin();
        await userEvent.type(screen.getByLabelText('username'), 'reader');
        await userEvent.type(screen.getByLabelText('password'), 'secret{Enter}');

        expect(await screen.findByRole('alert')).toHaveTextContent('emailNotConfirmedNoAddress');
    });

    it.each(['bad_credentials', 'bad password', 'something else entirely'])(
        'offers no resend for a 403 saying %s',
        async (message) => {
            login.mockRejectedValue(new ApiError('forbidden', 403, { body: { message } }));
            renderLogin();
            await userEvent.type(screen.getByLabelText('username'), 'reader');
            await userEvent.type(screen.getByLabelText('password'), 'secret{Enter}');

            await screen.findByRole('alert');
            expect(screen.queryByRole('button', { name: 'activationResend' })).toBeNull();
        },
    );

    it('resends with the login and password typed in the form', async () => {
        await signInUnconfirmed();

        await userEvent.click(screen.getByRole('button', { name: 'activationResend' }));

        expect(resendActivation).toHaveBeenCalledWith({ username: 'reader', password: 'secret' });
        expect(await screen.findByRole('status')).toHaveTextContent('activationResent');
    });

    it.each([
        ['username', 'login'],
        ['password', 'password'],
    ])('drops the notice once the %s changes', async (label) => {
        await signInUnconfirmed();

        await userEvent.type(screen.getByLabelText(label), 'x');

        expect(screen.queryByRole('alert')).toBeNull();
        expect(screen.queryByRole('button', { name: 'activationResend' })).toBeNull();
    });
});
