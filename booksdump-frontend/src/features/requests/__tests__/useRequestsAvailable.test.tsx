import React from 'react';
import { act, render, screen, waitFor } from '@testing-library/react';

import { ApiError } from '@/api/errors';
import * as requestsApi from '@/api/requests';
import * as moderationApi from '@/api/moderationRequests';
import { activeNavItem, useNavItems } from '@/shared/layout/navItems';
import {
    resetRequestsAccess,
    useRequestsAccessFor,
} from '@/features/requests/useRequestsAvailable';
import { summary } from '@/features/requests/__tests__/fixtures';

vi.mock('react-i18next', () => ({ useTranslation: () => ({ t: (key: string) => key }) }));
vi.mock('@/context/AuthContext', () => ({ useAuth: () => ({ user: null }) }));
vi.mock('@/api/requests', async (importOriginal) => ({
    ...(await importOriginal<typeof import('@/api/requests')>()),
    getSummary: vi.fn(),
}));
vi.mock('@/api/moderationRequests', async (importOriginal) => ({
    ...(await importOriginal<typeof import('@/api/moderationRequests')>()),
    listModerationRequests: vi.fn(),
}));

const getSummary = vi.mocked(requestsApi.getSummary);
const listModeration = vi.mocked(moderationApi.listModerationRequests);

type Reader = { username: string; is_moderator?: boolean } | null;

/** The section row's items for a reader, as the row builds them. */
const Nav: React.FC<{ user: Reader }> = ({ user }) => {
    const access = useRequestsAccessFor(user);
    const items = useNavItems(false, null, access.available);
    return (
        <ul>
            {items.map((item) => (
                <li key={item.id}>{item.id}</li>
            ))}
        </ul>
    );
};

const ids = () => screen.getAllByRole('listitem').map((li) => li.textContent);

describe('useRequestsAvailable and the section row', () => {
    beforeEach(() => {
        getSummary.mockReset();
        listModeration.mockReset();
        act(() => resetRequestsAccess());
    });

    it('has no «Мам, купи» item while the summary answers 404', async () => {
        getSummary.mockRejectedValue(new ApiError('not found', 404));
        render(<Nav user={{ username: 'reader' }} />);
        await waitFor(() => expect(getSummary).toHaveBeenCalledTimes(1));
        await act(async () => {});
        expect(ids()).toEqual(['books', 'favourites', 'collections']);
    });

    it('adds the item after Подборки once the summary answers', async () => {
        getSummary.mockResolvedValue(summary());
        render(<Nav user={{ username: 'reader' }} />);
        await waitFor(() =>
            expect(ids()).toEqual(['books', 'favourites', 'collections', 'requests']),
        );
    });

    it('claims the public list and its tabs, never the reader’s own requests', () => {
        const paths = ['/requests', '/requests?tab=buying', '/requests/mine', '/requests/mine/x'];
        const Probe: React.FC = () => {
            const items = useNavItems(false, null, true);
            return (
                <dl>
                    {paths.map((path) => (
                        <dd key={path} title={path}>
                            {activeNavItem(items, path)?.id ?? 'none'}
                        </dd>
                    ))}
                </dl>
            );
        };
        render(<Probe />);
        expect(paths.map((path) => screen.getByTitle(path).textContent)).toEqual([
            'requests',
            'requests',
            'none',
            'none',
        ]);
    });

    it('asks once per account, whoever asks', async () => {
        getSummary.mockResolvedValue(summary());
        render(
            <>
                <Nav user={{ username: 'reader' }} />
                <Nav user={{ username: 'reader' }} />
            </>,
        );
        await waitFor(() => expect(screen.getAllByText('requests')).toHaveLength(2));
        expect(getSummary).toHaveBeenCalledTimes(1);
    });

    it('forgets the answer when the signed-in identity changes, and asks again', async () => {
        getSummary.mockResolvedValueOnce(summary());
        const { rerender } = render(<Nav user={{ username: 'reader' }} />);
        await waitFor(() => expect(ids()).toContain('requests'));

        // Logout and a login of the same name, now outside the audience.
        getSummary.mockRejectedValueOnce(new ApiError('not found', 404));
        act(() => resetRequestsAccess());
        rerender(<Nav user={{ username: 'reader' }} />);
        await waitFor(() => expect(getSummary).toHaveBeenCalledTimes(2));
        await waitFor(() => expect(ids()).not.toContain('requests'));
    });

    it('drops an answer that arrives for an identity that is gone', async () => {
        let answer: (value: requestsApi.RequestsSummary) => void = () => {};
        getSummary.mockImplementationOnce(
            () =>
                new Promise((resolve) => {
                    answer = resolve;
                }),
        );
        getSummary.mockRejectedValueOnce(new ApiError('not found', 404));
        const { rerender } = render(<Nav user={{ username: 'reader' }} />);
        await waitFor(() => expect(getSummary).toHaveBeenCalledTimes(1));

        act(() => resetRequestsAccess());
        rerender(<Nav user={{ username: 'reader' }} />);
        await waitFor(() => expect(getSummary).toHaveBeenCalledTimes(2));
        // The first identity's late yes must not open the section.
        await act(async () => answer(summary()));
        expect(ids()).not.toContain('requests');
    });

    it('reads the moderators’ queue for a moderator', async () => {
        getSummary.mockResolvedValue(summary());
        listModeration.mockResolvedValue({ items: [], counts: { open: 9, closed: 3, queue: 4 } });
        const Probe: React.FC = () => (
            <output>
                {String(useRequestsAccessFor({ username: 'mod', is_moderator: true }).queue)}
            </output>
        );
        render(<Probe />);
        await waitFor(() => expect(screen.getByRole('status')).toHaveTextContent('4'));
        expect(listModeration).toHaveBeenCalledWith('open', 1);
    });
});
