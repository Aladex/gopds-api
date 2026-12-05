import { act, renderHook } from '@testing-library/react';
import { toast } from 'sonner';

import { useProfileForm } from '@/features/profile/useProfileForm';
import * as authApi from '@/api/auth';
import { ApiError } from '@/api/errors';

// What the profile says when the server refuses the new password: the reason,
// not the generic save error. Everything the hook reaches for is mocked, so
// the hook itself is the only thing under test here.

vi.mock('react-i18next', () => ({
    useTranslation: () => ({ t: (key: string) => key }),
}));
vi.mock('react-router', () => ({
    useNavigate: () => vi.fn(),
}));
vi.mock('@/context/AuthContext', () => ({
    useAuth: () => ({
        logout: vi.fn(),
        updateUser: vi.fn(),
        user: { username: 'reader', first_name: 'Reader', last_name: '' },
    }),
}));
vi.mock('@/api/auth', () => ({ updateCurrentUser: vi.fn() }));
vi.mock('sonner', () => ({ toast: { success: vi.fn(), error: vi.fn() } }));

const updateCurrentUser = vi.mocked(authApi.updateCurrentUser);

beforeEach(() => {
    vi.clearAllMocks();
});

describe('useProfileForm save failures', () => {
    it('says the password is too short when the server says so', async () => {
        updateCurrentUser.mockRejectedValue(
            new ApiError('bad request', 400, { body: { message: 'bad_password' } }),
        );
        const { result } = renderHook(() => useProfileForm(true));

        await act(async () => {
            await result.current.handleUserChange();
        });

        expect(toast.error).toHaveBeenCalledWith('badPassword');
        expect(toast.error).not.toHaveBeenCalledWith('profileSaveError');
    });

    it('keeps the generic message for every other refusal', async () => {
        updateCurrentUser.mockRejectedValue(new ApiError('boom', 500));
        const { result } = renderHook(() => useProfileForm(true));

        await act(async () => {
            await result.current.handleUserChange();
        });

        expect(toast.error).toHaveBeenCalledWith('profileSaveError');
    });
});
