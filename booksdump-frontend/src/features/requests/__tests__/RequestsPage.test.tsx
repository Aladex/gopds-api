import React from 'react';
import { act, render, screen, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { MemoryRouter, Route, Routes, useParams } from 'react-router';

import i18n from '@/app/i18n';
import RequestsPage from '@/features/requests/RequestsPage';
import * as requestsApi from '@/api/requests';
import type { RequestPage } from '@/api/requests';
import { daysAgo, publicRequest, summary } from '@/features/requests/__tests__/fixtures';

vi.mock('@/api/requests', async (importOriginal) => {
    const actual = await importOriginal<typeof import('@/api/requests')>();
    return {
        ...actual,
        listRequests: vi.fn(),
        getRequest: vi.fn(),
        vote: vi.fn(),
        unvote: vi.fn(),
        complain: vi.fn(),
        linkUpload: vi.fn(),
    };
});

const access = vi.hoisted(() => ({
    state: {
        available: true,
        known: true,
        summary: undefined as unknown,
    },
    refresh: vi.fn(),
}));
vi.mock('@/features/requests/useRequestsAvailable', () => ({
    useRequestsAvailable: () => access.state,
    refreshRequestsAccess: access.refresh,
}));
vi.mock('@/context/AuthContext', () => ({
    useAuth: () => ({ user: { username: 'irina_k', is_moderator: false } }),
}));
vi.mock('sonner', () => ({ toast: { success: vi.fn(), error: vi.fn(), info: vi.fn() } }));

const api = vi.mocked(requestsApi);

const page = (items: RequestPage['items'], counts = { waiting: 12, buying: 2, appeared: 4 }) => ({
    items,
    counts,
});

// The book's own page stands in for itself: what matters here is the road to it.
const BookPage: React.FC = () => {
    const { id } = useParams<{ id: string }>();
    return <div>book page {id}</div>;
};

const renderPage = (path = '/requests') =>
    render(
        <MemoryRouter initialEntries={[path]}>
            <Routes>
                <Route path="/requests" element={<RequestsPage />} />
                <Route path="/books/book/:id" element={<BookPage />} />
                <Route path="/404" element={<div>not found</div>} />
            </Routes>
        </MemoryRouter>,
    );

const rowOf = (title: string) =>
    screen.getByRole('heading', { name: title }).closest('li') as HTMLElement;

describe('RequestsPage', () => {
    beforeEach(async () => {
        vi.clearAllMocks();
        access.state = { available: true, known: true, summary: summary() };
        await act(() => i18n.changeLanguage('ru'));
    });

    it('is called «Заявки», and its status tabs are named apart from the heading', async () => {
        api.listRequests.mockResolvedValue(page([publicRequest()]));
        const { unmount } = renderPage();
        expect(await screen.findByRole('heading', { level: 1, name: 'Заявки' })).toBeInTheDocument();
        expect(screen.getByRole('tablist', { name: 'Статус заявок' })).toBeInTheDocument();
        unmount();

        await act(() => i18n.changeLanguage('en'));
        renderPage();
        expect(await screen.findByRole('heading', { level: 1, name: 'Requests' })).toBeInTheDocument();
        expect(screen.getByRole('tablist', { name: 'Request status' })).toBeInTheDocument();
    });

    it('votes and takes the vote back, the count always the server’s', async () => {
        api.listRequests.mockResolvedValue(page([publicRequest({ voters: 5 })]));
        // Others voted meanwhile: the answers carry counts the page could not guess.
        api.vote.mockResolvedValue({
            request: { ...publicRequest({ voters: 9, you_wait: true }) } as never,
        });
        api.unvote.mockResolvedValue({ result: 'withdrawn' });
        api.getRequest.mockResolvedValue(publicRequest({ voters: 7, you_wait: false }));
        renderPage();

        const row = await screen.findByRole('heading', { name: 'Оккульттрегер' });
        const item = row.closest('li') as HTMLElement;
        expect(within(item).getByText('ждут 5')).toBeInTheDocument();

        await userEvent.click(within(item).getByRole('button', { name: 'Я тоже жду' }));
        expect(await within(item).findByText('ждут 9, вы среди них')).toBeInTheDocument();
        expect(api.vote).toHaveBeenCalledWith(publicRequest().id);
        expect(api.unvote).not.toHaveBeenCalled();

        await userEvent.click(within(item).getByRole('button', { name: 'Вы ждёте' }));
        expect(await within(item).findByText('ждут 7')).toBeInTheDocument();
        expect(api.unvote).toHaveBeenCalledWith(publicRequest().id);
        expect(within(item).getByRole('button', { name: 'Я тоже жду' })).toBeInTheDocument();
    });

    it('offers «У меня есть файл» only when uploads are open to the reader', async () => {
        api.listRequests.mockResolvedValue(page([publicRequest()]));
        access.state = { available: true, known: true, summary: summary({ can_upload: false }) };
        const { unmount } = renderPage();
        await screen.findByRole('heading', { name: 'Оккульттрегер' });
        expect(screen.queryByRole('button', { name: 'У меня есть файл' })).not.toBeInTheDocument();
        unmount();

        access.state = { available: true, known: true, summary: summary({ can_upload: true }) };
        renderPage();
        await screen.findByRole('heading', { name: 'Оккульттрегер' });
        expect(
            within(rowOf('Оккульттрегер')).getByRole('button', { name: 'У меня есть файл' }),
        ).toBeInTheDocument();
    });

    it('renders a title that looks like markup as the text it is', async () => {
        const title = '<img src=x onerror=alert(1)>';
        api.listRequests.mockResolvedValue(
            page([publicRequest({ title, author: '<b>автор</b>' })]),
        );
        const { container } = renderPage();

        expect(await screen.findByRole('heading', { name: title })).toBeInTheDocument();
        expect(screen.getByText('<b>автор</b>')).toBeInTheDocument();
        expect(container.querySelector('img')).toBeNull();
        expect(container.querySelector('b')).toBeNull();
    });

    it('writes «Автор не указан» for a request without an author', async () => {
        api.listRequests.mockResolvedValue(page([publicRequest({ author: '' })]));
        renderPage();
        expect(await screen.findByText('Автор не указан')).toBeInTheDocument();
    });

    it('says where each appeared book came from, how many waited, and opens its page', async () => {
        const closed = daysAgo(3);
        const date = new Date(closed);
        const dd = `${String(date.getDate()).padStart(2, '0')}.${String(date.getMonth() + 1).padStart(2, '0')}`;
        const shown = (title: string, source: requestsApi.RequestSource, waited: number) =>
            publicRequest({
                id: `id-${source}`,
                title,
                status: 'appeared',
                source,
                book_id: 600 + waited,
                closed_at: closed,
                voters: 0,
                voters_at_close: waited,
            });
        api.listRequests.mockResolvedValue(
            page([
                shown('Берлин, Аденауэрплатц', 'bought', 7),
                shown('Зимняя дорога', 'upload', 3),
                shown('Стихи разных лет', 'archive', 2),
                shown('Сказки', 'free', 5),
                shown('Мастер и Маргарита', 'catalog', 1),
            ]),
        );
        renderPage('/requests?tab=appeared');

        await screen.findByRole('heading', { name: 'Берлин, Аденауэрплатц' });
        expect(api.listRequests).toHaveBeenCalledWith('appeared', 1, expect.anything());
        expect(screen.getByText('За последний месяц')).toBeInTheDocument();
        const line = (title: string) => within(rowOf(title));
        expect(
            line('Берлин, Аденауэрплатц').getByText(`Купили по заявке ${dd}, ждали 7`),
        ).toBeInTheDocument();
        expect(
            line('Зимняя дорога').getByText(`Загрузил читатель ${dd}, ждали 3`),
        ).toBeInTheDocument();
        expect(
            line('Стихи разных лет').getByText(
                `Нашлась в новом архиве ${dd}, покупать не пришлось, ждали 2`,
            ),
        ).toBeInTheDocument();
        expect(line('Сказки').getByText(`Нашлась бесплатно ${dd}, ждали 5`)).toBeInTheDocument();
        expect(
            line('Мастер и Маргарита').getByText('Уже была в библиотеке, ждал 1'),
        ).toBeInTheDocument();
        // An appeared row has nothing to vote on.
        expect(screen.queryByRole('button', { name: 'Я тоже жду' })).not.toBeInTheDocument();

        // An appeared book is opened on its own page, from a real link — not
        // read straight away from the list.
        const open = line('Зимняя дорога').getByRole('link', { name: 'Открыть' });
        expect(open).toHaveAttribute('href', '/books/book/603');
        expect(screen.queryByRole('button', { name: 'Читать' })).toBeNull();

        await userEvent.click(open);
        expect(await screen.findByText('book page 603')).toBeInTheDocument();
    });

    it('offers «Открыть» only where there is a book to open', async () => {
        // An appeared request names its book; should one arrive without it,
        // there is nothing to open and nothing pretends to.
        api.listRequests.mockResolvedValue(
            page([
                publicRequest({
                    id: 'no-book',
                    title: 'Без книги',
                    status: 'appeared',
                    source: 'archive',
                    closed_at: daysAgo(2),
                }),
            ]),
        );
        renderPage('/requests?tab=appeared');

        expect(await screen.findByRole('heading', { name: 'Без книги' })).toBeInTheDocument();
        expect(screen.queryByRole('link', { name: 'Открыть' })).toBeNull();
    });

    it('keeps the tab in the address and counts the open tabs', async () => {
        api.listRequests.mockResolvedValue(page([publicRequest()]));
        renderPage();
        await screen.findByRole('heading', { name: 'Оккульттрегер' });
        expect(screen.getByRole('tab', { name: 'Ждут 12' })).toHaveAttribute(
            'aria-selected',
            'true',
        );
        expect(screen.getByRole('tab', { name: 'Покупаем 2' })).toBeInTheDocument();
        expect(screen.getByRole('tab', { name: 'Появились' })).toBeInTheDocument();

        await userEvent.click(screen.getByRole('tab', { name: 'Покупаем 2' }));
        expect(api.listRequests).toHaveBeenLastCalledWith('buying', 1, expect.anything());
    });

    it('sends a complaint from the «···» menu', async () => {
        api.listRequests.mockResolvedValue(page([publicRequest()]));
        api.complain.mockResolvedValue({ result: 'complained' });
        renderPage();
        const item = rowOf(
            await screen
                .findByRole('heading', { name: 'Оккульттрегер' })
                .then(() => 'Оккульттрегер'),
        );

        await userEvent.click(within(item).getByRole('button', { name: 'Ещё' }));
        await userEvent.click(await screen.findByRole('menuitem', { name: 'Пожаловаться' }));
        await userEvent.type(await screen.findByLabelText('Что не так (необязательно)'), 'реклама');
        await userEvent.click(screen.getByRole('button', { name: 'Отправить жалобу' }));
        expect(api.complain).toHaveBeenCalledWith(publicRequest().id, 'реклама');
    });

    // Review round 2: a second click while page two was on its way asked
    // for page three, dropped page two's answer and lost those rows for good.
    it('does not skip page two when «Показать ещё» is clicked again before its answer', async () => {
        const first = Array.from({ length: 20 }, (_, i) =>
            publicRequest({ id: `page-one-${i}`, title: `First ${i}` }),
        );
        const counts = { waiting: 60, buying: 0, appeared: 0 };
        api.listRequests.mockImplementation((_tab, page) =>
            page === 1 ? Promise.resolve({ items: first, counts }) : new Promise(() => {}),
        );
        renderPage();
        await screen.findByRole('heading', { name: 'First 0' });
        await userEvent.dblClick(screen.getByRole('button', { name: 'Показать ещё' }));
        expect(api.listRequests.mock.calls.map((args) => args[1])).toEqual([1, 2]);
    });

    it('is not found while requests are closed to the reader', async () => {
        access.state = { available: false, known: true, summary: undefined };
        api.listRequests.mockResolvedValue(page([]));
        renderPage();
        expect(await screen.findByText('not found')).toBeInTheDocument();
    });
});
