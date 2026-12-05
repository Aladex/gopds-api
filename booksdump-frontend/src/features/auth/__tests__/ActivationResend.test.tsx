import { act, fireEvent, render, screen } from '@testing-library/react';

import ActivationResend from '@/features/auth/ActivationResend';
import * as authApi from '@/api/auth';
import { ApiError } from '@/api/errors';

const translate = (key: string) => key;
const translation = { t: translate };
vi.mock('react-i18next', () => ({ useTranslation: () => translation }));

vi.mock('@/api/auth', () => ({ resendActivation: vi.fn() }));
const resendActivation = vi.mocked(authApi.resendActivation);

function renderButton() {
    return render(<ActivationResend username="reader" password="secret" />);
}

function button() {
    return screen.getByRole('button', { name: 'activationResend' });
}

// fireEvent rather than userEvent: these tests run on fake timers, and a
// click is all they need.
async function press() {
    await act(async () => {
        fireEvent.click(button());
    });
}

beforeEach(() => {
    vi.clearAllMocks();
    vi.useFakeTimers();
    resendActivation.mockResolvedValue({ message: 'activation_sent', email: 'r***@example.com' });
});

afterEach(() => {
    vi.useRealTimers();
});

describe('ActivationResend', () => {
    it('sends the credentials it was given', async () => {
        renderButton();

        await press();

        expect(resendActivation).toHaveBeenCalledWith({ username: 'reader', password: 'secret' });
    });

    it('says the email went out and holds the button for a minute', async () => {
        renderButton();

        await press();

        expect(screen.getByRole('status')).toHaveTextContent('activationResent');
        expect(button()).toBeDisabled();

        await act(async () => {
            await vi.advanceTimersByTimeAsync(59_000);
        });
        expect(button()).toBeDisabled();

        await act(async () => {
            await vi.advanceTimersByTimeAsync(1_000);
        });
        expect(button()).toBeEnabled();
    });

    it('explains the minute limit and waits as long as the server says', async () => {
        resendActivation.mockRejectedValue(
            new ApiError('limited', 429, {
                body: { message: 'too_many_requests', limit: 'minute', retry_after: 30 },
            }),
        );
        renderButton();

        await press();

        expect(screen.getByRole('status')).toHaveTextContent('activationResendMinute');
        expect(button()).toBeDisabled();
        await act(async () => {
            await vi.advanceTimersByTimeAsync(30_000);
        });
        expect(button()).toBeEnabled();
    });

    it('treats the per-IP limiter, which names no limit, as the minute one', async () => {
        resendActivation.mockRejectedValue(
            new ApiError('limited', 429, { body: { error: 'too_many_requests' } }),
        );
        renderButton();

        await press();

        expect(screen.getByRole('status')).toHaveTextContent('activationResendMinute');
    });

    it('explains the day limit and holds the button until the server allows again', async () => {
        resendActivation.mockRejectedValue(
            new ApiError('limited', 429, {
                body: { message: 'too_many_requests', limit: 'day', retry_after: 80_000 },
            }),
        );
        renderButton();

        await press();

        expect(screen.getByRole('status')).toHaveTextContent('activationResendDay');
        expect(button()).toBeDisabled();
        await act(async () => {
            await vi.advanceTimersByTimeAsync(79_999_000);
        });
        expect(button()).toBeDisabled();

        // A page left open until then gets the button back without a reload.
        await act(async () => {
            await vi.advanceTimersByTimeAsync(1_000);
        });
        expect(button()).toBeEnabled();
        expect(screen.getByRole('status')).not.toHaveTextContent('activationResendDay');
    });

    it('says so when the address has been confirmed meanwhile', async () => {
        resendActivation.mockRejectedValue(
            new ApiError('conflict', 409, { body: { message: 'already_active' } }),
        );
        renderButton();

        await press();

        expect(screen.getByRole('status')).toHaveTextContent('activationResendAlreadyActive');
    });

    it('reports any other failure without blaming a limit', async () => {
        resendActivation.mockRejectedValue(new ApiError('offline', 0));
        renderButton();

        await press();

        expect(screen.getByRole('status')).toHaveTextContent('activationResendFailed');
        expect(button()).toBeEnabled();
    });

    it('shows its question before the button when given one', () => {
        render(
            <ActivationResend username="reader" password="secret" prompt="activationNotArrived" />,
        );

        expect(screen.getByText('activationNotArrived')).toBeInTheDocument();
    });
});
