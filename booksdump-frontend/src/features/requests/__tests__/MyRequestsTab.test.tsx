import React from 'react';
import { act, render, screen, within, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { MemoryRouter, Route, Routes, useParams } from 'react-router';

import i18n from '@/app/i18n';
import * as requestsApi from '@/api/requests';
import type { OwnRequest, RequestStatus } from '@/api/requests';
import MyRequestsTab from '@/features/requests/MyRequestsTab';
import OwnPagesHeader from '@/features/requests/OwnPagesHeader';
import { day } from '@/features/requests/requestText';
import { daysAgo, ownRequest, summary } from '@/features/requests/__tests__/fixtures';

vi.mock('@/api/requests', async (importOriginal) => ({
    ...(await importOriginal<typeof import('@/api/requests')>()),
    listMine: vi.fn(),
    markMineSeen: vi.fn(),
    unvote: vi.fn(),
    getRequest: vi.fn(),
    getSummary: vi.fn(),
}));

const state = vi.hoisted(() => ({
    requests: { available: true, known: true, summary: undefined as unknown },
    uploads: { available: true as boolean | undefined, changed: false },
    refresh: vi.fn(),
}));
vi.mock('@/features/requests/useRequestsAvailable', () => ({
    useRequestsAvailable: () => state.requests,
    refreshRequestsAccess: state.refresh,
}));
vi.mock('@/features/uploads/uploadsAccess', () => ({
    useUploadsAccess: () => state.uploads,
}));
vi.mock('@/context/AuthContext', () => ({
    useAuth: () => ({ user: { username: 'irina_k', is_moderator: false } }),
}));
vi.mock('@/features/requests/RequestSheet', () => ({
    default: ({ open }: { open: boolean }) =>
        open ? <div role="dialog" aria-label="request sheet" /> : null,
}));
vi.mock('sonner', () => ({ toast: { success: vi.fn(), error: vi.fn() } }));

const api = vi.mocked(requestsApi);

const mine = (items: OwnRequest[], openOwn = 2) => ({ items, open_own: openOwn, open_limit: 10 });

// The book's own page stands in for itself: what matters here is the road to it.
const BookPage: React.FC = () => {
    const { id } = useParams<{ id: string }>();
    return <div>book page {id}</div>;
};

const renderTab = () =>
    render(
        <MemoryRouter initialEntries={['/requests/mine']}>
            <Routes>
                <Route path="/requests/mine" element={<MyRequestsTab />} />
                <Route path="/books/book/:id" element={<BookPage />} />
                <Route path="/404" element={<div>not found</div>} />
            </Routes>
        </MemoryRouter>,
    );

const rowOf = (title: string) =>
    screen.getByRole('heading', { name: title }).closest('li') as HTMLElement;

describe('MyRequestsTab', () => {
    beforeEach(async () => {
        vi.clearAllMocks();
        state.requests = { available: true, known: true, summary: summary() };
        state.uploads = { available: true, changed: false };
        api.markMineSeen.mockResolvedValue({ result: 'ok' });
        await act(() => i18n.changeLanguage('ru'));
    });

    it('counts the open ones, offers a new one, and marks the list seen', async () => {
        api.listMine.mockResolvedValue(mine([ownRequest()]));
        renderTab();
        expect(await screen.findByText('Открыто 2 из 10')).toBeInTheDocument();
        await vi.waitFor(() => expect(api.markMineSeen).toHaveBeenCalledTimes(1));
        expect(state.refresh).toHaveBeenCalled();
        await userEvent.click(screen.getByRole('button', { name: 'Новая заявка' }));
        expect(screen.getByRole('dialog', { name: 'request sheet' })).toBeInTheDocument();
    });

    it('names every status as the design does', async () => {
        const statuses: [RequestStatus, string][] = [
            ['waiting', 'Ждёт покупки'],
            ['claimed', 'Покупаем'],
            ['bought', 'Купили, скоро добавим'],
            ['appeared', 'Появилась'],
            ['not_possible', 'Не получится'],
            ['removed', 'Убрана'],
            ['merged', 'Объединена с другой заявкой'],
            ['abandoned', 'Закрыта: больше никто не ждёт'],
        ];
        api.listMine.mockResolvedValue(
            mine(
                statuses.map(([status]) =>
                    ownRequest({
                        id: `id-${status}`,
                        title: `Книга ${status}`,
                        status,
                        book_id: 9,
                    }),
                ),
            ),
        );
        renderTab();
        await screen.findByRole('heading', { name: 'Книга waiting' });
        for (const [status, label] of statuses) {
            expect(within(rowOf(`Книга ${status}`)).getByText(label)).toBeInTheDocument();
        }
    });

    it('says who else waits and since when the reader asked', async () => {
        const filed = daysAgo(13);
        api.listMine.mockResolvedValue(
            mine([
                ownRequest({ title: 'Оккульттрегер', voters: 5, voted_at: filed }),
                ownRequest({
                    id: 'joined',
                    title: 'Сезон отравленных плодов',
                    voters: 2,
                    filed_by_you: false,
                    voted_at: filed,
                }),
            ]),
        );
        renderTab();
        const filedRow = within(
            await screen
                .findByRole('heading', { name: 'Оккульттрегер' })
                .then(() => rowOf('Оккульттрегер')),
        );
        expect(filedRow.getByText('кроме вас ждут ещё 4')).toBeInTheDocument();
        expect(filedRow.getByText(`Заявка от ${day(filed, true)}`)).toBeInTheDocument();
        const joinedRow = within(rowOf('Сезон отравленных плодов'));
        expect(joinedRow.getByText('кроме вас ждёт ещё 1')).toBeInTheDocument();
        expect(joinedRow.getByText(`Ждёте с ${day(filed, true)}`)).toBeInTheDocument();
    });

    it('takes the vote back on «Мне уже не нужно», and the row closes', async () => {
        api.listMine.mockResolvedValue(mine([ownRequest()]));
        api.unvote.mockResolvedValue({ result: 'withdrawn' });
        // The reader's own request had no other voter, so it closed.
        api.getSummary.mockResolvedValue(summary({ open_own: 1 }));
        renderTab();
        const row = await screen
            .findByRole('heading', { name: 'Оккульттрегер' })
            .then(() => rowOf('Оккульттрегер'));
        await userEvent.click(within(row).getByRole('button', { name: 'Мне уже не нужно' }));
        expect(api.unvote).toHaveBeenCalledWith(ownRequest().id);
        expect(await within(row).findByText('Вы больше не ждёте эту книгу.')).toBeInTheDocument();
        expect(within(row).queryByRole('button', { name: 'Мне уже не нужно' })).toBeNull();
        expect(within(row).queryByText('Ждёт покупки')).toBeNull();
        expect(await screen.findByText('Открыто 1 из 10')).toBeInTheDocument();
    });

    // Review round 2: the count is of requests the reader filed and still
    // open, the server's to say. Leaving someone else's request, or one others
    // still wait for, frees no slot.
    it('takes the open count from the server after a withdrawal, not one less', async () => {
        api.listMine.mockResolvedValue(mine([ownRequest({ filed_by_you: false, voters: 3 })], 2));
        api.unvote.mockResolvedValue({ result: 'withdrawn' });
        api.getSummary.mockResolvedValue(summary({ open_own: 2 }));
        renderTab();
        await screen.findByText('Открыто 2 из 10');
        await userEvent.click(screen.getByRole('button', { name: 'Мне уже не нужно' }));
        await screen.findByText('Вы больше не ждёте эту книгу.');
        await waitFor(() => expect(api.getSummary).toHaveBeenCalled());
        expect(screen.getByText('Открыто 2 из 10')).toBeInTheDocument();
    });

    it('offers «Мне уже не нужно» only while the request is open', async () => {
        api.listMine.mockResolvedValue(
            mine([
                ownRequest({ id: 'a', title: 'Покупают', status: 'claimed' }),
                ownRequest({ id: 'b', title: 'Купили', status: 'bought' }),
                ownRequest({ id: 'c', title: 'Отказ', status: 'not_possible' }),
                ownRequest({ id: 'd', title: 'Есть', status: 'appeared', book_id: 5 }),
            ]),
        );
        renderTab();
        await screen.findByRole('heading', { name: 'Покупают' });
        expect(
            within(rowOf('Покупают')).getByRole('button', { name: 'Мне уже не нужно' }),
        ).toBeInTheDocument();
        expect(
            within(rowOf('Купили')).getByRole('button', { name: 'Мне уже не нужно' }),
        ).toBeInTheDocument();
        expect(
            within(rowOf('Отказ')).queryByRole('button', { name: 'Мне уже не нужно' }),
        ).toBeNull();
        expect(
            within(rowOf('Есть')).queryByRole('button', { name: 'Мне уже не нужно' }),
        ).toBeNull();
    });

    it('gives the moderator’s answer, the way to the book, and the merged-into request', async () => {
        api.listMine.mockResolvedValue(
            mine([
                ownRequest({
                    id: 'np',
                    title: 'Альманах «Пашня», выпуск 4',
                    status: 'not_possible',
                    reason_class: 'no_ebook',
                    reason_text: 'выходил только на бумаге, электронной версии нет.',
                }),
                ownRequest({
                    id: 'rm',
                    title: 'Реклама',
                    status: 'removed',
                    reason_class: 'rude_or_ad',
                }),
                ownRequest({
                    id: 'ap',
                    title: 'Берлин, Аденауэрплатц',
                    status: 'appeared',
                    book_id: 77,
                }),
                ownRequest({
                    id: 'mg',
                    title: 'Берлин Аденауэр',
                    status: 'merged',
                    merged_into: 'ap',
                }),
                ownRequest({ id: 'away', title: 'Стихи', status: 'merged', merged_into: 'gone' }),
            ]),
        );
        api.getRequest.mockResolvedValue(ownRequest({ id: 'gone', title: 'Стихи разных лет' }));
        renderTab();
        await screen.findByRole('heading', { name: 'Альманах «Пашня», выпуск 4' });

        expect(
            within(rowOf('Альманах «Пашня», выпуск 4')).getByText(
                'выходил только на бумаге, электронной версии нет.',
            ),
        ).toBeInTheDocument();
        expect(
            within(rowOf('Альманах «Пашня», выпуск 4')).getByText('Ответ модератора:'),
        ).toBeInTheDocument();
        expect(within(rowOf('Реклама')).getByText('грубость или реклама')).toBeInTheDocument();

        // The book is opened on its own page, from a real link.
        const open = within(rowOf('Берлин, Аденауэрплатц')).getByRole('link', { name: 'Открыть' });
        expect(open).toHaveAttribute('href', '/books/book/77');
        expect(screen.queryByRole('button', { name: 'Читать' })).toBeNull();

        const target = within(rowOf('Берлин Аденауэр')).getByRole('link', {
            name: 'Объединена с заявкой «Берлин, Аденауэрплатц»',
        });
        expect(target).toHaveAttribute('href', '/requests/mine#request-ap');
        expect(
            await within(rowOf('Стихи')).findByText('Объединена с заявкой «Стихи разных лет»'),
        ).toBeInTheDocument();
        expect(api.getRequest).toHaveBeenCalledWith('gone');
    });

    it('opens the appeared book on its own page', async () => {
        api.listMine.mockResolvedValue(
            mine([ownRequest({ id: 'ap', title: 'Берлин, Аденауэрплатц', status: 'appeared', book_id: 77 })]),
        );
        renderTab();

        await screen.findByRole('heading', { name: 'Берлин, Аденауэрплатц' });
        await userEvent.click(
            within(rowOf('Берлин, Аденауэрплатц')).getByRole('link', { name: 'Открыть' }),
        );

        expect(await screen.findByText('book page 77')).toBeInTheDocument();
    });

    it('is not found while requests are closed', async () => {
        state.requests = { available: false, known: true, summary: undefined };
        api.listMine.mockResolvedValue(mine([]));
        renderTab();
        expect(await screen.findByText('not found')).toBeInTheDocument();
    });
});

describe('OwnPagesHeader', () => {
    beforeEach(async () => {
        await act(() => i18n.changeLanguage('ru'));
    });

    const header = (path: string) =>
        render(
            <MemoryRouter initialEntries={[path]}>
                <OwnPagesHeader />
            </MemoryRouter>,
        );

    it('names the page after what is open and gives each open feature its tab', () => {
        state.requests = { available: true, known: true, summary: summary() };
        state.uploads = { available: true, changed: false };
        const both = header('/requests/mine');
        expect(
            screen.getByRole('heading', { level: 1, name: 'Заявки и загрузки' }),
        ).toBeInTheDocument();
        const tabs = screen.getAllByRole('link');
        expect(tabs.map((tab) => [tab.textContent, tab.getAttribute('href')])).toEqual([
            ['Заявки', '/requests/mine'],
            ['Загрузки', '/uploads'],
        ]);
        expect(screen.getByRole('link', { current: 'page' })).toHaveTextContent('Заявки');
        both.unmount();

        state.uploads = { available: undefined, changed: false };
        const requestsOnly = header('/requests/mine');
        expect(screen.getByRole('heading', { level: 1, name: 'Мои заявки' })).toBeInTheDocument();
        expect(screen.getAllByRole('link').map((tab) => tab.textContent)).toEqual(['Заявки']);
        requestsOnly.unmount();

        state.requests = { available: false, known: true, summary: undefined };
        state.uploads = { available: true, changed: false };
        header('/uploads');
        expect(screen.getByRole('heading', { level: 1, name: 'Мои загрузки' })).toBeInTheDocument();
        expect(screen.getAllByRole('link').map((tab) => tab.textContent)).toEqual(['Загрузки']);
    });
});
