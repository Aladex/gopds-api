import React from 'react';
import { act, render, screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { MemoryRouter } from 'react-router';

import * as authApi from '@/api/auth';
import { AuthProvider, useAuth } from '@/context/AuthContext';
import { resetRequestsAccess } from '@/features/requests/useRequestsAvailable';
import { resetUploadsAccess } from '@/features/uploads/uploadsAccess';

// Whether «Заявки» and the uploads are open was answered for one account.
// The answers go at the identity boundary, beside the transport's own reset,
// and stay through a change of the same reader's profile.

vi.mock('@/features/requests/useRequestsAvailable', () => ({ resetRequestsAccess: vi.fn() }));
vi.mock('@/features/uploads/uploadsAccess', () => ({ resetUploadsAccess: vi.fn() }));
vi.mock('react-i18next', () => ({
    useTranslation: () => ({ t: (key: string) => key, i18n: { language: 'ru' } }),
}));
vi.mock('sonner', () => ({ toast: { success: vi.fn(), error: vi.fn() } }));
vi.mock('@/api/auth', () => ({
    logout: vi.fn().mockResolvedValue(undefined),
    getCsrfToken: vi.fn().mockResolvedValue({ csrf_token: 'csrf' }),
    getCurrentUser: vi.fn(),
    getInit: vi.fn(),
    refreshSession: vi.fn().mockResolvedValue(undefined),
    updateCurrentUser: vi.fn().mockResolvedValue({}),
}));

const reset = vi.mocked(resetRequestsAccess);
const resetUploads = vi.mocked(resetUploadsAccess);

const Probe: React.FC = () => {
    const { user, logout, updateLang } = useAuth();
    return (
        <>
            <span data-testid="who">{user?.username ?? 'nobody'}</span>
            <button type="button" onClick={() => void updateLang('en')}>
                lang
            </button>
            <button type="button" onClick={() => void logout()}>
                out
            </button>
        </>
    );
};

describe('AuthProvider and the requests and uploads access', () => {
    beforeEach(() => {
        vi.clearAllMocks();
        window.history.replaceState({}, '', '/books/page/1');
    });

    it('drops the answer when the identity changes, and keeps it for a profile change', async () => {
        vi.mocked(authApi.getInit).mockResolvedValue({
            csrf_token: 'csrf',
            user: { username: 'reader', books_lang: 'ru' },
        } as never);
        render(
            <MemoryRouter initialEntries={['/books/page/1']}>
                <AuthProvider>
                    <Probe />
                </AuthProvider>
            </MemoryRouter>,
        );
        await waitFor(() => expect(screen.getByTestId('who')).toHaveTextContent('reader'));
        expect(reset).toHaveBeenCalledTimes(1);
        expect(resetUploads).toHaveBeenCalledTimes(1);

        await userEvent.click(screen.getByRole('button', { name: 'lang' }));
        await act(async () => {});
        expect(reset).toHaveBeenCalledTimes(1);
        expect(resetUploads).toHaveBeenCalledTimes(1);

        await userEvent.click(screen.getByRole('button', { name: 'out' }));
        await waitFor(() => expect(screen.getByTestId('who')).toHaveTextContent('nobody'));
        expect(reset).toHaveBeenCalledTimes(2);
        expect(resetUploads).toHaveBeenCalledTimes(2);
    });
});
