import React from 'react';
import { render, screen, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { MemoryRouter, useLocation } from 'react-router';

import ProfileContent from '@/features/profile/ProfileContent';

// «Заявки и загрузки» is one row for both features: it stands while either is
// open, its badge counts what changed in both, and it leads to whichever
// changed. The moderation row counts both queues.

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

const requests = vi.hoisted(() => ({
    state: {
        available: false,
        known: true,
        summary: undefined as { changed: number } | undefined,
        queue: undefined as number | undefined,
    },
}));
vi.mock('@/features/requests/useRequestsAvailable', () => ({
    useRequestsAccessFor: () => requests.state,
}));

const Where: React.FC = () => <span data-testid="where">{useLocation().pathname}</span>;

const renderProfile = (inSheet: boolean, onClose = vi.fn()) =>
    render(
        <MemoryRouter initialEntries={['/books/page/1']}>
            <Where />
            <ProfileContent open inSheet={inSheet} onClose={onClose} />
        </MemoryRouter>,
    );

const openRequests = (changed: number, queue?: number) => {
    requests.state = { available: true, known: true, summary: { changed }, queue };
};

describe('ProfileContent «Заявки и загрузки»', () => {
    beforeEach(() => {
        form.user = { username: 'reader', is_superuser: false, is_moderator: false };
        access.state = { available: undefined, changed: false, pending: undefined };
        requests.state = { available: false, known: true, summary: undefined, queue: undefined };
    });

    it('stands for requests alone, as «Мои заявки»', async () => {
        openRequests(0);
        renderProfile(false);
        const row = screen.getByRole('link', { name: 'requests.mine.onlyTitle' });
        await userEvent.click(row);
        expect(screen.getByTestId('where')).toHaveTextContent('/requests/mine');
    });

    it('is one row for both, its badge the sum of what changed in each', () => {
        access.state = { available: true, changed: true, pending: undefined };
        openRequests(2);
        renderProfile(true);
        const rows = screen.getAllByRole('link', { name: /requests.profileLink|uploads.link/ });
        expect(rows).toHaveLength(1);
        expect(rows[0]).toHaveTextContent('3');
        expect(rows[0]).toHaveAttribute('href', '/requests/mine');
    });

    it('leads to the uploads when only they changed', () => {
        access.state = { available: true, changed: true, pending: undefined };
        openRequests(0);
        renderProfile(true);
        const row = screen.getByRole('link', { name: /requests.profileLink/ });
        expect(row).toHaveAttribute('href', '/uploads');
        expect(row).toHaveTextContent('1');
    });

    it('carries no badge while nothing changed', () => {
        access.state = { available: true, changed: false, pending: undefined };
        openRequests(0);
        renderProfile(true);
        const row = screen.getByRole('link', { name: 'requests.profileLink' });
        expect(row).toHaveAttribute('href', '/requests/mine');
        expect(within(row).queryByText(/^\d+$/)).toBeNull();
    });

    it('counts both queues on the moderator’s row, and leads to requests alone when uploads are closed', () => {
        form.user = { username: 'mod', is_superuser: false, is_moderator: true };
        openRequests(0, 4);
        const first = renderProfile(true);
        let queue = screen.getByRole('link', { name: /moderation.link/ });
        expect(queue).toHaveAttribute('href', '/moderation/requests');
        expect(queue).toHaveTextContent('4');
        first.unmount();

        access.state = { available: true, changed: false, pending: '3' };
        renderProfile(true);
        queue = screen.getByRole('link', { name: /moderation.link/ });
        expect(queue).toHaveAttribute('href', '/moderation/uploads');
        expect(queue).toHaveTextContent('7');
    });
});
