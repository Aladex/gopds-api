import { render, screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { MemoryRouter } from 'react-router';

import Registration from '@/features/auth/Registration';
import * as authApi from '@/api/auth';
import { ApiError } from '@/api/errors';

// t must keep a stable identity across renders: a mock that returns a fresh
// function every call spins any component with an effect keyed on t.
// Interpolated values are kept visible so a test can see which address a
// message names.
const translate = (key: string, options?: { email?: string }) =>
    options?.email !== undefined ? `${key} ${options.email}` : key;
// i18n as well as t: the verse behind this screen picks its language
// from it, so a stub with only a translator leaves it undefined.
const translation = { t: translate, i18n: { language: 'ru' } };
vi.mock('react-i18next', () => ({ useTranslation: () => translation }));

// The corner language toggle reaches for the account context and is not what
// these screens are under test for; it has tests of its own.
vi.mock('@/shared/layout/InterfaceLanguageToggle', () => ({ default: () => null }));

const navigate = vi.fn();
vi.mock('react-router', async () => {
    const actual = await vi.importActual<typeof import('react-router')>('react-router');
    return { ...actual, useNavigate: () => navigate };
});

vi.mock('@/api/auth', () => ({ register: vi.fn(), resendActivation: vi.fn() }));
const register = vi.mocked(authApi.register);
const resendActivation = vi.mocked(authApi.resendActivation);

function renderRegistration() {
    return render(
        <MemoryRouter>
            <Registration />
        </MemoryRouter>,
    );
}

async function fillForm() {
    await userEvent.type(screen.getByLabelText('usernameRegistration'), 'reader');
    await userEvent.type(screen.getByLabelText('email'), 'reader@example.com');
    await userEvent.type(screen.getByLabelText('password'), 'verysecret');
    await userEvent.type(screen.getByLabelText('inviteCode'), 'invite');
}

beforeEach(() => {
    vi.clearAllMocks();
    register.mockResolvedValue(undefined);
    resendActivation.mockResolvedValue({ message: 'activation_sent', email: 'r***@example.com' });
});

describe('Registration form wiring', () => {
    it('is a real form with a real submit button', () => {
        const { container } = renderRegistration();

        expect(container.querySelector('form')).not.toBeNull();
        expect(screen.getByRole('button', { name: 'registerButton' })).toHaveAttribute(
            'type',
            'submit',
        );
    });

    it('tells the browser this password is a new one', () => {
        renderRegistration();

        // new-password is what makes a manager offer to generate and then save
        // a password rather than trying to fill an existing one in.
        expect(screen.getByLabelText('usernameRegistration')).toHaveAttribute(
            'autocomplete',
            'username',
        );
        expect(screen.getByLabelText('email')).toHaveAttribute('autocomplete', 'email');
        expect(screen.getByLabelText('password')).toHaveAttribute('autocomplete', 'new-password');
    });

    it('submits on Enter once every field is filled', async () => {
        renderRegistration();
        await fillForm();

        await userEvent.type(screen.getByLabelText('usernameRegistration'), '{Enter}');

        await waitFor(() =>
            expect(register).toHaveBeenCalledWith({
                username: 'reader',
                email: 'reader@example.com',
                password: 'verysecret',
                invite: 'invite',
            }),
        );
    });

    it('will not submit a half-filled form', async () => {
        renderRegistration();
        await userEvent.type(screen.getByLabelText('usernameRegistration'), 'reader');

        expect(screen.getByRole('button', { name: 'registerButton' })).toBeDisabled();
    });
});

describe('Registration password minimum', () => {
    it('says under the field what the minimum is', () => {
        renderRegistration();

        expect(screen.getByLabelText('password')).toHaveAccessibleDescription(
            'passwordMinimum',
        );
    });

    it('keeps the submit disabled while the password is under eight characters', async () => {
        renderRegistration();
        await userEvent.type(screen.getByLabelText('usernameRegistration'), 'reader');
        await userEvent.type(screen.getByLabelText('email'), 'reader@example.com');
        await userEvent.type(screen.getByLabelText('password'), 'seven77');
        await userEvent.type(screen.getByLabelText('inviteCode'), 'invite');

        expect(screen.getByRole('button', { name: 'registerButton' })).toBeDisabled();

        await userEvent.type(screen.getByLabelText('password'), '7');

        expect(screen.getByRole('button', { name: 'registerButton' })).toBeEnabled();
    });

    it('counts characters, not UTF-16 units', async () => {
        renderRegistration();
        await userEvent.type(screen.getByLabelText('usernameRegistration'), 'reader');
        await userEvent.type(screen.getByLabelText('email'), 'reader@example.com');
        // Four emoji are four characters and eight UTF-16 units.
        await userEvent.type(screen.getByLabelText('password'), '🙂🙂🙂🙂');
        await userEvent.type(screen.getByLabelText('inviteCode'), 'invite');

        expect(screen.getByRole('button', { name: 'registerButton' })).toBeDisabled();
    });
});

describe('Registration outcomes', () => {
    it('replaces the form with the check-your-mail notice', async () => {
        const { container } = renderRegistration();
        await fillForm();

        await userEvent.click(screen.getByRole('button', { name: 'registerButton' }));

        expect(
            await screen.findByText('registrationSentTo reader@example.com'),
        ).toBeInTheDocument();
        expect(container.querySelector('form')).toBeNull();
    });

    it('offers to send the link again with the credentials just registered', async () => {
        renderRegistration();
        await fillForm();
        await userEvent.click(screen.getByRole('button', { name: 'registerButton' }));

        expect(await screen.findByText('activationNotArrived')).toBeInTheDocument();
        await userEvent.click(screen.getByRole('button', { name: 'activationResend' }));

        expect(resendActivation).toHaveBeenCalledWith({
            username: 'reader',
            password: 'verysecret',
        });
        expect(await screen.findByRole('status')).toHaveTextContent('activationResent');
    });

    it.each([
        ['bad_invite', 'badInvite'],
        ['bad_username', 'badUsername'],
        ['bad_email', 'badEmail'],
        ['bad_password', 'badPassword'],
        ['bad_form', 'badForm'],
        ['user_exists', 'userExists'],
        ['CSRF token invalid', 'csrfTokenInvalid'],
        ['something else entirely', 'registrationError'],
    ])('explains a rejection saying %s', async (error, expected) => {
        register.mockRejectedValue(new ApiError('bad request', 400, { body: { error } }));
        renderRegistration();
        await fillForm();

        await userEvent.click(screen.getByRole('button', { name: 'registerButton' }));

        expect(await screen.findByRole('alert')).toHaveTextContent(expected);
    });

    it('reads the reason out of message when the backend sends it there', async () => {
        register.mockRejectedValue(
            new ApiError('bad request', 400, { body: { message: 'user_exists' } }),
        );
        renderRegistration();
        await fillForm();

        await userEvent.click(screen.getByRole('button', { name: 'registerButton' }));

        expect(await screen.findByRole('alert')).toHaveTextContent('userExists');
    });

    it('offers a way back to the sign-in screen', async () => {
        renderRegistration();

        await userEvent.click(screen.getByRole('button', { name: 'BackButton' }));

        expect(navigate).toHaveBeenCalledWith('/login');
    });
});

// The account the server creates carries the trimmed login and address, so
// everything that happens after a successful registration — the address on
// the success screen, the credentials the resend proves ownership with —
// must speak those trimmed values. The password is never trimmed.
describe('Registration normalization', () => {
    it('sends the trimmed login and address, and the password as typed', async () => {
        renderRegistration();
        await userEvent.type(screen.getByLabelText('usernameRegistration'), '  reader  ');
        await userEvent.type(screen.getByLabelText('email'), '  reader@example.com  ');
        await userEvent.type(screen.getByLabelText('password'), '  abcdef  ');
        await userEvent.type(screen.getByLabelText('inviteCode'), 'invite');

        await userEvent.click(screen.getByRole('button', { name: 'registerButton' }));

        await waitFor(() =>
            expect(register).toHaveBeenCalledWith({
                username: 'reader',
                email: 'reader@example.com',
                password: '  abcdef  ',
                invite: 'invite',
            }),
        );
    });

    it('shows the success screen the address that was sent', async () => {
        renderRegistration();
        await userEvent.type(screen.getByLabelText('usernameRegistration'), 'reader');
        await userEvent.type(screen.getByLabelText('email'), '  reader@example.com  ');
        await userEvent.type(screen.getByLabelText('password'), 'verysecret');
        await userEvent.type(screen.getByLabelText('inviteCode'), 'invite');

        await userEvent.click(screen.getByRole('button', { name: 'registerButton' }));

        // The identity normalizer keeps the match exact. A type="email" input
        // never holds leading or trailing whitespace — the browser strips it —
        // so this pins that the address shown is the one that was sent.
        expect(
            await screen.findByText('registrationSentTo reader@example.com', {
                normalizer: (text) => text,
            }),
        ).toBeInTheDocument();
    });

    it('resends with the trimmed login and the password as typed', async () => {
        renderRegistration();
        await userEvent.type(screen.getByLabelText('usernameRegistration'), '  reader  ');
        await userEvent.type(screen.getByLabelText('email'), 'reader@example.com');
        await userEvent.type(screen.getByLabelText('password'), '  abcdef  ');
        await userEvent.type(screen.getByLabelText('inviteCode'), 'invite');
        await userEvent.click(screen.getByRole('button', { name: 'registerButton' }));

        await screen.findByText('activationNotArrived');
        await userEvent.click(screen.getByRole('button', { name: 'activationResend' }));

        expect(resendActivation).toHaveBeenCalledWith({
            username: 'reader',
            password: '  abcdef  ',
        });
    });
});
