import { render, screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';

import ProfileContent from '@/features/profile/ProfileContent';

// The password half of the profile's security tab: the minimum a new password
// must meet, said under the field, and the Save held while one is being typed
// that does not meet it. The form state is mocked here — the policy itself has
// tests of its own, and this is about the wiring.

const form = vi.hoisted(() => ({ newPassword: '', showPasswordFields: false }));
vi.mock('@/features/profile/useProfileForm', () => ({
    useProfileForm: () => ({
        firstName: 'Reader',
        lastName: '',
        oldPassword: '',
        newPassword: form.newPassword,
        showPasswordFields: form.showPasswordFields,
        user: { username: 'reader' },
        setFirstName: vi.fn(),
        setLastName: vi.fn(),
        setOldPassword: vi.fn(),
        setNewPassword: vi.fn(),
        handleUserChange: vi.fn(),
        handleDropSessions: vi.fn(),
        handleLogout: vi.fn(),
        togglePasswordFields: vi.fn(),
        resetFields: vi.fn(),
    }),
}));
vi.mock('@/features/kindle/KindleSettings', () => ({
    default: () => null,
    CardButtonSettings: () => null,
}));
vi.mock('@/features/opds/OpdsInfo', () => ({ OpdsConnection: () => null }));
vi.mock('@/shared/layout/InterfaceLanguageToggle', () => ({ default: () => null }));
vi.mock('@/shared/layout/ThemeChoice', () => ({ default: () => null }));

const translation = { t: (key: string) => key, i18n: { language: 'ru' } };
vi.mock('react-i18next', () => ({
    useTranslation: () => translation,
    Trans: ({ i18nKey }: { i18nKey: string }) => i18nKey,
}));

async function openSecurityTab() {
    render(<ProfileContent open onClose={vi.fn()} />);
    await userEvent.click(screen.getByRole('tab', { name: 'profileTab.security' }));
}

const save = () => screen.getByRole('button', { name: 'save' });

describe('the profile password minimum', () => {
    it('says under the new-password field what the minimum is', async () => {
        form.showPasswordFields = true;
        await openSecurityTab();

        expect(screen.getByLabelText('newPassword')).toHaveAccessibleDescription(
            'passwordMinimum',
        );
    });

    it('holds the Save while a typed new password is under eight characters', async () => {
        form.showPasswordFields = true;
        form.newPassword = 'seven77';
        await openSecurityTab();

        expect(save()).toBeDisabled();
    });

    it('counts characters, not UTF-16 units', async () => {
        form.showPasswordFields = true;
        form.newPassword = '🙂🙂🙂🙂';
        await openSecurityTab();

        expect(save()).toBeDisabled();
    });

    it('lets a name-only Save through with the password fields left empty', async () => {
        form.showPasswordFields = true;
        form.newPassword = '';
        await openSecurityTab();

        // An empty new password is "no change", not a short password.
        expect(save()).toBeEnabled();
    });

    it('lets an eight-character new password be saved', async () => {
        form.showPasswordFields = true;
        form.newPassword = 'пароль12';
        await openSecurityTab();

        expect(save()).toBeEnabled();
    });
});
