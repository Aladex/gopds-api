import React from 'react';
import { render, screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { MemoryRouter, Route, Routes } from 'react-router';

import UsersTable from '@/features/admin/UsersTable';
import * as adminApi from '@/api/admin';

const translation = { t: (key: string, fallback?: unknown) => (typeof fallback === 'string' ? fallback : key), i18n: { language: 'en' } };
vi.mock('react-i18next', () => ({ useTranslation: () => translation }));
vi.mock('@/shared/hooks/useMediaQuery', () => ({ useMediaQuery: () => false, default: () => false }));
vi.mock('@/api/admin', () => ({ listUsers: vi.fn(), changeUser: vi.fn(), deleteUser: vi.fn() }));

const listUsers = vi.mocked(adminApi.listUsers);
const changeUser = vi.mocked(adminApi.changeUser);

const reader = (isModerator: boolean) => ({
    id: 3,
    username: 'reader',
    email: 'reader@example.org',
    first_name: '',
    last_name: '',
    active: true,
    is_superuser: false,
    is_moderator: isModerator,
    date_joined: new Date(Date.now() - 86_400_000).toISOString(),
    last_login: new Date().toISOString(),
});

const openEditor = async () => {
    render(
        <MemoryRouter initialEntries={['/admin/users/1']}>
            <Routes>
                <Route path="/admin/users/:page" element={<UsersTable />} />
            </Routes>
        </MemoryRouter>,
    );
    await userEvent.click(await screen.findByRole('button', { name: 'edit: reader' }));
    return screen.findByRole('checkbox', { name: 'moderator' });
};

describe('the moderator flag in the user editor', () => {
    beforeEach(() => {
        listUsers.mockReset();
        changeUser.mockReset().mockResolvedValue(undefined as never);
    });

    it('shows the stored flag and saves a grant', async () => {
        listUsers.mockResolvedValue({ users: [reader(false)], length: 1 } as never);
        const box = await openEditor();
        expect(box).not.toBeChecked();
        await userEvent.click(box);
        await userEvent.click(screen.getByRole('button', { name: 'save' }));
        await waitFor(() => expect(changeUser).toHaveBeenCalledTimes(1));
        expect(changeUser.mock.calls[0][0]).toBe('update');
        expect(changeUser.mock.calls[0][1]).toMatchObject({ id: 3, is_moderator: true, is_superuser: false });
    });

    it('saves a revocation', async () => {
        listUsers.mockResolvedValue({ users: [reader(true)], length: 1 } as never);
        const box = await openEditor();
        expect(box).toBeChecked();
        await userEvent.click(box);
        await userEvent.click(screen.getByRole('button', { name: 'save' }));
        await waitFor(() => expect(changeUser).toHaveBeenCalledTimes(1));
        expect(changeUser.mock.calls[0][1]).toMatchObject({ is_moderator: false });
    });
});
