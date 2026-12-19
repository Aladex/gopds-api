import { render, screen } from '@testing-library/react';

import ProfileContent from '@/features/profile/ProfileContent';

vi.mock('@/features/profile/useProfileForm', () => ({
    useProfileForm: () => ({
        firstName: 'Reader',
        lastName: '',
        oldPassword: '',
        newPassword: '',
        showPasswordFields: false,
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
vi.mock('@/shared/layout/CalmChoice', () => ({
    default: () => <div data-testid="calm-choice" />,
}));

const translation = { t: (key: string) => key, i18n: { language: 'en' } };
vi.mock('react-i18next', () => ({
    useTranslation: () => translation,
    Trans: ({ i18nKey }: { i18nKey: string }) => i18nKey,
}));

it('puts the animation choice beside the theme in the profile', () => {
    render(<ProfileContent open onClose={vi.fn()} />);
    const theme = screen.getByRole('heading', { name: 'theme' }).parentElement;

    expect(theme?.nextElementSibling).toHaveTextContent('animation');
    expect(screen.getByTestId('calm-choice')).toBeInTheDocument();
});
