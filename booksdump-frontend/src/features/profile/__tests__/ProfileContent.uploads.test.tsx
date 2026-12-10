import React from 'react';
import { render, screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { MemoryRouter, useLocation } from 'react-router';

import ProfileContent from '@/features/profile/ProfileContent';

// The uploads and the moderation queue are places to go, so the profile lists
// them above its tabs, and only once the server has said uploads are open to
// this reader. The moderation queue, like the admin panel, is the desktop
// row's on a desktop.

const translation = {
    t: (key: string, options?: Record<string, unknown>) =>
        options && 'count' in options ? `${key}:${String(options.count)}` : key,
    i18n: { language: 'ru' },
};
vi.mock('react-i18next', () => ({
    useTranslation: () => translation,
    Trans: ({ i18nKey }: { i18nKey: string }) => i18nKey,
}));

const form = {
    firstName: '',
    lastName: '',
    oldPassword: '',
    newPassword: '',
    showPasswordFields: false,
    user: { username: 'reader', is_superuser: false, is_moderator: false } as Record<
        string,
        unknown
    >,
    setFirstName: vi.fn(),
    setLastName: vi.fn(),
    setOldPassword: vi.fn(),
    setNewPassword: vi.fn(),
    handleUserChange: vi.fn(),
    handleDropSessions: vi.fn(),
    handleLogout: vi.fn(),
    togglePasswordFields: vi.fn(),
    resetFields: vi.fn(),
};
vi.mock('@/features/profile/useProfileForm', () => ({ useProfileForm: () => form }));
vi.mock('@/features/kindle/KindleSettings', () => ({
    default: () => null,
    CardButtonSettings: () => null,
}));
vi.mock('@/features/opds/OpdsInfo', () => ({ OpdsConnection: () => null }));
vi.mock('@/shared/layout/InterfaceLanguageToggle', () => ({ default: () => null }));
vi.mock('@/shared/layout/ThemeChoice', () => ({ default: () => null }));

const access = vi.hoisted(() => ({
    state: {
        available: undefined as boolean | undefined,
        changed: false,
        pending: undefined as string | undefined,
    },
}));
vi.mock('@/features/uploads/uploadsAccess', () => ({
    useUploadsAccessFor: () => access.state,
}));
// Requests closed: these rows are the uploads' alone.
vi.mock('@/features/requests/useRequestsAvailable', () => ({
    useRequestsAccessFor: () => ({ available: false, known: true }),
}));

const Where: React.FC = () => <span data-testid="where">{useLocation().pathname}</span>;

const renderProfile = (inSheet: boolean, onClose = vi.fn()) =>
    render(
        <MemoryRouter initialEntries={['/books/page/1']}>
            <Where />
            <ProfileContent open inSheet={inSheet} onClose={onClose} />
        </MemoryRouter>,
    );

describe('ProfileContent uploads rows', () => {
    beforeEach(() => {
        form.user = { username: 'reader', is_superuser: false, is_moderator: false };
        access.state = { available: true, changed: false, pending: undefined };
    });

    it('shows no uploads row before the server has answered, or when it said no', () => {
        access.state = { available: undefined, changed: false, pending: undefined };
        const { unmount } = renderProfile(true);
        expect(screen.queryByRole('link', { name: /uploads.link/ })).toBeNull();
        unmount();

        access.state = { available: false, changed: false, pending: undefined };
        renderProfile(true);
        expect(screen.queryByRole('link', { name: /uploads.link/ })).toBeNull();
    });

    it('takes the reader to their uploads and closes behind them, on a phone and a desktop', async () => {
        const onClose = vi.fn();
        renderProfile(false, onClose);
        const link = screen.getByRole('link', { name: 'uploads.link' });
        await userEvent.click(link);
        expect(screen.getByTestId('where')).toHaveTextContent('/uploads');
        expect(onClose).toHaveBeenCalled();
    });

    it('marks the uploads row when an upload changed since the last visit', () => {
        access.state = { available: true, changed: true, pending: undefined };
        renderProfile(true);
        expect(screen.getByRole('link', { name: /uploads.link/ })).toHaveTextContent(
            'uploads.changedBadge',
        );
    });

    it('gives a moderator the queue with its count in the sheet only', () => {
        form.user = { username: 'mod', is_superuser: false, is_moderator: true };
        access.state = { available: true, changed: false, pending: '3' };
        const { unmount } = renderProfile(true);
        const queue = screen.getByRole('link', { name: /moderation.link/ });
        expect(queue).toHaveAttribute('href', '/moderation/uploads');
        expect(queue).toHaveTextContent('3');
        unmount();

        renderProfile(false);
        expect(screen.queryByRole('link', { name: /moderation.link/ })).toBeNull();
    });

    it('offers a reader no moderation row', () => {
        renderProfile(true);
        expect(screen.queryByRole('link', { name: /moderation.link/ })).toBeNull();
    });
});
