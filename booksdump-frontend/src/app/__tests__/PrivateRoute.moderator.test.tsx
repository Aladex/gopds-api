import React from 'react';
import { render, screen } from '@testing-library/react';
import { MemoryRouter, Route, Routes } from 'react-router';

import PrivateRoute from '@/app/PrivateRoute';
import uploadsRoutes from '@/app/routes/uploadsRoutes';

// The moderation pages are behind requireModerator: a reader without the
// moderator right is sent to the 404 page before anything is asked of the
// moderation API.

const auth = vi.hoisted(() => ({
    user: { username: 'reader', is_superuser: false, is_moderator: false } as Record<
        string,
        unknown
    >,
}));

vi.mock('@/context/AuthContext', () => ({
    useAuth: () => ({ isAuthenticated: true, isLoaded: true, isLoading: false, user: auth.user }),
}));
vi.mock('@/api/system', () => ({ getDonateMethods: vi.fn().mockResolvedValue([]) }));
vi.mock('@/shared/layout/Header', () => ({ default: () => null }));
vi.mock('@/shared/layout/Footer', () => ({ default: () => null }));
vi.mock('@/shared/layout/SectionRow', () => ({ default: () => null }));
vi.mock('@/features/catalogue/LanguagePrompt', () => ({ default: () => null }));
vi.mock('@/features/catalogue/CatalogueSearchContext', () => ({
    CatalogueSearchProvider: ({ children }: { children: React.ReactNode }) => children,
}));
vi.mock('@/features/profile/ProfileDrawer', () => ({ default: () => null }));
vi.mock('@/features/profile/ProfileDialog', () => ({ default: () => null }));
vi.mock('@/features/moderation/ModerationPage', () => ({ default: () => <div>moderation</div> }));

const renderModeration = () =>
    render(
        <MemoryRouter initialEntries={['/moderation/uploads']}>
            <Routes>
                <Route
                    path="/moderation/uploads"
                    element={
                        <PrivateRoute requireModerator>
                            <div>queue</div>
                        </PrivateRoute>
                    }
                />
                <Route path="/404" element={<div>not found</div>} />
            </Routes>
        </MemoryRouter>,
    );

describe('PrivateRoute requireModerator', () => {
    it('sends a reader without the moderator right to the 404 page', () => {
        auth.user = { username: 'reader', is_superuser: false, is_moderator: false };
        renderModeration();
        expect(screen.getByText('not found')).toBeInTheDocument();
        expect(screen.queryByText('queue')).toBeNull();
    });

    it('lets a moderator in', () => {
        auth.user = { username: 'mod', is_superuser: false, is_moderator: true };
        renderModeration();
        expect(screen.getByText('queue')).toBeInTheDocument();
    });

    it('turns a reader away from the requests tab too', () => {
        auth.user = { username: 'reader', is_superuser: false, is_moderator: false };
        render(
            <MemoryRouter initialEntries={['/moderation/requests']}>
                <Routes>
                    {uploadsRoutes}
                    <Route path="/404" element={<div>not found</div>} />
                </Routes>
            </MemoryRouter>,
        );
        expect(screen.getByText('not found')).toBeInTheDocument();
        expect(screen.queryByText('moderation')).toBeNull();
    });
});
