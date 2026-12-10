import React from 'react';
import { act, render, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { MemoryRouter, Route, Routes, useLocation } from 'react-router';

import i18n from '@/app/i18n';
import { ApiError } from '@/api/errors';
import * as moderationApi from '@/api/moderationRequests';
import type { ModerationRequest } from '@/api/moderationRequests';
import RequestQueue from '@/features/moderation/RequestQueue';
import ModerationPage from '@/features/moderation/ModerationPage';
import { daysAgo, moderationRequest } from '@/features/requests/__tests__/fixtures';

vi.mock('@/api/moderationRequests', async (importOriginal) => ({
    ...(await importOriginal<typeof import('@/api/moderationRequests')>()),
    listModerationRequests: vi.fn(),
    getModerationRequest: vi.fn(),
    actOnRequest: vi.fn(),
}));
vi.mock('@/api/requests', async (importOriginal) => ({
    ...(await importOriginal<typeof import('@/api/requests')>()),
    lookup: vi.fn(),
}));
vi.mock('@/api/books', async (importOriginal) => ({
    ...(await importOriginal<typeof import('@/api/books')>()),
    listBooks: vi.fn(),
}));

const state = vi.hoisted(() => ({
    requests: { available: true, known: true, queue: 3 as number | undefined },
    uploads: {
        available: true as boolean | undefined,
        changed: false,
        pending: '2' as string | undefined,
    },
    refresh: vi.fn(),
}));
vi.mock('@/features/requests/useRequestsAvailable', () => ({
    useRequestsAvailable: () => state.requests,
    refreshRequestsAccess: state.refresh,
}));
vi.mock('@/features/uploads/uploadsAccess', () => ({
    useUploadsAccess: () => state.uploads,
    notePending: vi.fn(),
}));
vi.mock('@/context/AuthContext', () => ({
    useAuth: () => ({ user: { username: 'oladio', is_moderator: true } }),
}));
vi.mock('@/features/moderation/ModerationQueue', () => ({
    default: () => <div>uploads queue</div>,
    MODERATION_UPLOADS_PATH: '/moderation/uploads',
}));
vi.mock('@/features/moderation/ModerationDetail', () => ({ default: () => null }));
vi.mock('sonner', () => ({ toast: { success: vi.fn(), error: vi.fn() } }));

const api = vi.mocked(moderationApi);

// Radix Select asks for pointer capture, which jsdom does not have.
beforeAll(() => {
    Element.prototype.hasPointerCapture ??= () => false;
    Element.prototype.releasePointerCapture ??= () => undefined;
});

const page = (items: ModerationRequest[], counts = { open: 12, closed: 31, queue: 3 }) => ({
    items,
    counts,
});

/** The list answers with the cards; each card then reads its own detail. */
const serve = (...items: ModerationRequest[]) => {
    api.listModerationRequests.mockResolvedValue(page(items));
    api.getModerationRequest.mockImplementation(async (id) => {
        const found = items.find((item) => item.id === id);
        if (!found) throw new ApiError('gone', 404);
        return found;
    });
};

const renderQueue = (path = '/moderation/requests') =>
    render(
        <MemoryRouter initialEntries={[path]}>
            <Routes>
                <Route path="/moderation/requests" element={<RequestQueue />} />
            </Routes>
        </MemoryRouter>,
    );

const card = async (title: string) =>
    (await screen.findByRole('heading', { name: title })).closest('article') as HTMLElement;

const buttons = (scope: HTMLElement) =>
    within(scope)
        .getAllByRole('button')
        .map((button) => button.getAttribute('aria-label') ?? button.textContent);

describe('RequestQueue', () => {
    beforeEach(async () => {
        vi.clearAllMocks();
        await act(() => i18n.changeLanguage('ru'));
    });

    it('draws each state with exactly its actions', async () => {
        serve(
            moderationRequest({ id: 'w', title: 'Ждёт', status: 'waiting' }),
            moderationRequest({
                id: 'c',
                title: 'Покупаем',
                status: 'claimed',
                claimed_by: { id: 1, username: 'oladio' },
                claimed_at: daysAgo(1),
            }),
            moderationRequest({
                id: 'b',
                title: 'Купили',
                status: 'bought',
                bought_at: daysAgo(2),
            }),
        );
        renderQueue();

        expect(buttons(await card('Ждёт'))).toEqual(['Беру покупать', 'Не получится', 'Ещё']);
        const claimed = await card('Покупаем');
        expect(buttons(claimed)).toEqual(['Купили', 'Отказаться от покупки']);
        expect(within(claimed).getByText(/^Покупает oladio/)).toBeInTheDocument();
        expect(
            within(claimed).getByText('Перед «Купили» каталог проверяется ещё раз.'),
        ).toBeInTheDocument();
        expect(buttons(await card('Купили'))).toEqual(['Привязать книгу']);
        expect(screen.getByRole('tab', { name: 'Открытые 12' })).toHaveAttribute(
            'aria-selected',
            'true',
        );
        expect(screen.getByRole('tab', { name: 'Закрытые 31' })).toBeInTheDocument();
    });

    it('puts a proposed book first, saying how it was matched', async () => {
        const match = {
            id: 41,
            book_id: 900,
            title: 'Справочник садовода Сибири',
            authors: '',
            lang: 'ru',
            added: daysAgo(2),
            verdict: 'entity' as const,
            state: 'pending' as const,
        };
        serve(
            moderationRequest({
                id: 'm',
                title: 'Справочник',
                pending_matches: 1,
                matches: [match],
            }),
            moderationRequest({
                id: 't',
                title: 'По названию',
                pending_matches: 1,
                matches: [{ ...match, id: 42, verdict: 'title_only' }],
            }),
        );
        api.actOnRequest.mockResolvedValue(
            moderationRequest({ id: 'm', title: 'Справочник', status: 'appeared' }),
        );
        renderQueue();

        const proposed = await card('Справочник');
        await within(proposed).findByText(/Сверка по автору, названию и языку\./);
        expect(buttons(proposed)).toEqual(['Да, это она', 'Нет']);
        expect(
            within(await card('По названию')).getByText(/Сверка только по названию\./),
        ).toBeInTheDocument();

        await userEvent.click(within(proposed).getByRole('button', { name: 'Да, это она' }));
        expect(api.actOnRequest).toHaveBeenCalledWith('m', {
            action: 'confirm_match',
            match_id: 41,
        });
    });

    it('reloads the card and says so when someone decided first', async () => {
        serve(moderationRequest({ id: 'w', title: 'Ждёт' }));
        api.actOnRequest.mockRejectedValue(
            new ApiError('conflict', 409, { body: { error: 'conflict' } }),
        );
        renderQueue();
        const waiting = await card('Ждёт');
        await within(waiting).findByRole('button', { name: 'Беру покупать' });
        const reads = api.getModerationRequest.mock.calls.length;

        await userEvent.click(within(waiting).getByRole('button', { name: 'Беру покупать' }));
        expect(api.actOnRequest).toHaveBeenCalledWith('w', { action: 'claim' });
        expect(
            await within(waiting).findByText('Кто-то уже решил эту заявку. Карточка обновлена.'),
        ).toBeInTheDocument();
        expect(api.getModerationRequest.mock.calls.length).toBeGreaterThan(reads);
    });

    it('shows what «Купили» found in the catalogue, and goes either way from there', async () => {
        const claimed = moderationRequest({
            id: 'c',
            title: 'Покупаем',
            status: 'claimed',
            claimed_by: { id: 1, username: 'oladio' },
            claimed_at: daysAgo(1),
        });
        serve(claimed);
        api.actOnRequest.mockRejectedValueOnce(
            new ApiError('present', 409, {
                body: {
                    error: 'looks_present',
                    catalog: [
                        {
                            book_id: 77,
                            title: 'Покупаем (2-е изд.)',
                            authors: 'Вера Богданова',
                            lang: 'ru',
                            added: daysAgo(1),
                        },
                    ],
                },
            }),
        );
        api.actOnRequest.mockResolvedValue({ ...claimed, status: 'bought' });
        renderQueue();
        const item = await card('Покупаем');

        await userEvent.click(within(item).getByRole('button', { name: 'Купили' }));
        expect(await within(item).findByText('Похоже, уже есть:')).toBeInTheDocument();
        expect(within(item).getByText('Покупаем (2-е изд.)')).toBeInTheDocument();

        await userEvent.click(within(item).getByRole('button', { name: 'Нет, купили' }));
        expect(api.actOnRequest).toHaveBeenLastCalledWith('c', { action: 'bought', force: true });
    });

    it('links the catalogue book when «Это она»', async () => {
        const claimed = moderationRequest({ id: 'c', title: 'Покупаем', status: 'claimed' });
        serve(claimed);
        api.actOnRequest.mockRejectedValueOnce(
            new ApiError('present', 409, {
                body: {
                    error: 'looks_present',
                    catalog: [
                        { book_id: 77, title: 'Есть', authors: '', lang: 'ru', added: daysAgo(1) },
                    ],
                },
            }),
        );
        api.actOnRequest.mockResolvedValue({ ...claimed, status: 'appeared' });
        renderQueue();
        const item = await card('Покупаем');
        await userEvent.click(within(item).getByRole('button', { name: 'Купили' }));
        await userEvent.click(await within(item).findByRole('button', { name: 'Это она' }));
        expect(api.actOnRequest).toHaveBeenLastCalledWith('c', {
            action: 'link',
            book_id: 77,
            source: 'catalog',
        });
    });

    it('holds «Убрать» until a reason is chosen, and for «другое» until it is explained', async () => {
        serve(moderationRequest({ id: 'w', title: 'тест тест 123', author: '' }));
        api.actOnRequest.mockResolvedValue(moderationRequest({ id: 'w', status: 'removed' }));
        renderQueue();
        const item = await card('тест тест 123');

        await userEvent.click(within(item).getByRole('button', { name: 'Ещё' }));
        await userEvent.click(await screen.findByRole('menuitem', { name: 'Убрать из списка' }));
        const form = within(item).getByRole('group', { name: 'Убрать из общего списка' });
        const remove = within(form).getByRole('button', { name: 'Убрать' });
        expect(remove).toBeDisabled();
        expect(within(form).getByText(/Решение подпишется: oladio\./)).toBeInTheDocument();

        await userEvent.click(within(form).getByRole('combobox', { name: 'Причина' }));
        await userEvent.click(await screen.findByRole('option', { name: 'другое' }));
        expect(remove).toBeDisabled();
        await userEvent.type(within(form).getByLabelText(/Пояснение/), 'это объявление о продаже');
        expect(remove).toBeEnabled();

        await userEvent.click(within(form).getByRole('combobox', { name: 'Причина' }));
        await userEvent.click(
            await screen.findByRole('option', { name: 'это не заявка на книгу' }),
        );
        await userEvent.clear(within(form).getByLabelText(/Пояснение/));
        expect(remove).toBeEnabled();
        await userEvent.click(remove);
        expect(api.actOnRequest).toHaveBeenCalledWith('w', {
            action: 'remove',
            class: 'not_a_book',
            text: '',
        });
    });

    it('writes shop links out in full, with a separate control to open them', async () => {
        serve(
            moderationRequest({
                id: 'w',
                title: 'Оккульттрегер',
                votes: [
                    {
                        user_id: 7,
                        username: 'irina_k',
                        link: 'https://www.litres.ru/book/aleksey-salnikov/okkulttreger-68531843/',
                        comment: 'Если можно, издание 2023 года.',
                        at: daysAgo(12),
                    },
                    {
                        user_id: 8,
                        username: 'boris',
                        link: 'javascript:alert(1)',
                        comment: '',
                        at: daysAgo(3),
                    },
                ],
            }),
        );
        renderQueue();
        const item = await card('Оккульттрегер');
        const url = 'https://www.litres.ru/book/aleksey-salnikov/okkulttreger-68531843/';
        const text = await within(item).findByText(url);
        expect(text.closest('a')).toBeNull();
        const open = within(item).getAllByRole('link', { name: 'Открыть ссылку' });
        expect(open).toHaveLength(1);
        expect(open[0]).toHaveAttribute('href', url);
        expect(open[0]).toHaveAttribute('target', '_blank');
        expect(open[0]).toHaveAttribute('rel', 'noopener noreferrer nofollow');
        expect(within(item).getByText('javascript:alert(1)').closest('a')).toBeNull();
        expect(within(item).getByText(/Если можно, издание 2023 года\./)).toBeInTheDocument();
    });

    // Dogfood 10.12: the language is the reader's choice now, and a
    // moderator buying the book has to know which edition is meant.
    it('names the language each request is in', async () => {
        const items = [
            moderationRequest({ id: 'en-1', title: 'Flatland', lang: 'en' }),
            moderationRequest({ id: 'ru-1', title: 'Оккульттрегер', lang: 'ru' }),
        ];
        api.listModerationRequests.mockResolvedValue({
            items,
            counts: { open: 2, closed: 0, queue: 2 },
        });
        api.getModerationRequest.mockImplementation(async (id) => items.find((x) => x.id === id)!);
        renderQueue();
        expect(within(await card('Flatland')).getByText('Язык: English')).toBeInTheDocument();
        expect(within(await card('Оккульттрегер')).getByText('Язык: Русский')).toBeInTheDocument();
    });

    it('keeps the next page in flight instead of skipping it on a second click', async () => {
        const items = Array.from({ length: 20 }, (_, i) =>
            moderationRequest({ id: `queue-${i}`, title: `Queue ${i}` }),
        );
        const counts = { open: 60, closed: 0, queue: 60 };
        api.listModerationRequests.mockImplementation((_state, p) =>
            p === 1 ? Promise.resolve({ items, counts }) : new Promise(() => {}),
        );
        api.getModerationRequest.mockImplementation(async (id) => items.find((x) => x.id === id)!);
        renderQueue();
        await screen.findByRole('heading', { name: 'Queue 0' });
        await userEvent.dblClick(screen.getByRole('button', { name: 'Показать ещё' }));
        expect(api.listModerationRequests.mock.calls.map((args) => args[1])).toEqual([1, 2]);
    });

    describe('a link to one request', () => {
        // The reviewer's fixture: 25 open requests, the linked one the 25th,
        // so on page two.
        const queue = Array.from({ length: 25 }, (_, i) =>
            moderationRequest({ id: `q${i + 1}`, title: `Queue ${i + 1}` }),
        );
        const counts = { open: 25, closed: 0, queue: 25 };
        let scrolled: Element[] = [];

        beforeEach(() => {
            scrolled = [];
            Element.prototype.scrollIntoView = vi.fn(function (this: Element) {
                scrolled.push(this);
            });
            api.listModerationRequests.mockImplementation(async (_state, p = 1) => ({
                items: queue.slice((p - 1) * 20, p * 20),
                counts,
            }));
            api.getModerationRequest.mockImplementation(async (id) => {
                const found = queue.find((x) => x.id === id);
                if (!found) throw new ApiError('gone', 404);
                return found;
            });
        });

        it('shows a request beyond the first page at the top, and brings it into view', async () => {
            renderQueue('/moderation/requests#request-q25');
            const target = await card('Queue 25');
            expect(target.id).toBe('request-q25');
            const titles = screen.getAllByRole('heading', { level: 3 }).map((h) => h.textContent);
            expect(titles[0]).toBe('Queue 25');
            expect(titles).toHaveLength(21);
            await waitFor(() => expect(scrolled).toContain(target));

            // Its own page brings it again: it stays one card, where it was put.
            await userEvent.click(screen.getByRole('button', { name: 'Показать ещё' }));
            await screen.findByRole('heading', { name: 'Queue 24' });
            expect(screen.getAllByRole('heading', { name: 'Queue 25' })).toHaveLength(1);
            expect(screen.getAllByRole('heading', { level: 3 })).toHaveLength(25);
        });

        it('scrolls to a request already on the first page, without moving it', async () => {
            renderQueue('/moderation/requests#request-q7');
            const target = await card('Queue 7');
            await waitFor(() => expect(scrolled).toContain(target));
            const titles = screen.getAllByRole('heading', { level: 3 }).map((h) => h.textContent);
            expect(titles.indexOf('Queue 7')).toBe(6);
            expect(titles).toHaveLength(20);
        });

        it('shows the queue as it is when the linked request is gone', async () => {
            renderQueue('/moderation/requests#request-nope');
            await screen.findByRole('heading', { name: 'Queue 1' });
            await waitFor(() =>
                expect(api.getModerationRequest).toHaveBeenCalledWith('nope', expect.anything()),
            );
            expect(screen.getAllByRole('heading', { level: 3 })).toHaveLength(20);
            expect(scrolled).toHaveLength(0);
        });
    });

    it('says on the closed tab how each one ended, who decided and when', async () => {
        serve(
            moderationRequest({
                id: 'x',
                title: 'Альманах',
                status: 'not_possible',
                closed_at: daysAgo(2),
                decided_by: 'oladio',
                reason_class: 'no_ebook',
            }),
        );
        renderQueue('/moderation/requests?state=closed');
        const item = await card('Альманах');
        expect(within(item).getByText(/^Не получится\. Решил oladio/)).toBeInTheDocument();
        expect(within(item).queryAllByRole('button')).toHaveLength(0);
        expect(api.listModerationRequests).toHaveBeenCalledWith('closed', 1, expect.anything());
    });
});

describe('ModerationPage with requests', () => {
    beforeEach(async () => {
        vi.clearAllMocks();
        api.listModerationRequests.mockResolvedValue(page([]));
        await act(() => i18n.changeLanguage('ru'));
    });

    const renderPage = (path: string) =>
        render(
            <MemoryRouter initialEntries={[path]}>
                <Routes>
                    <Route path="/moderation/*" element={<ModerationPage />} />
                    <Route path="/404" element={<div>not found</div>} />
                </Routes>
            </MemoryRouter>,
        );

    it('gives each open feature its tab, with its count', () => {
        state.requests = { available: true, known: true, queue: 3 };
        state.uploads = { available: true, changed: false, pending: '2' };
        renderPage('/moderation/requests');
        const tabs = screen
            .getAllByRole('link')
            .map((tab) => [tab.textContent, tab.getAttribute('href')]);
        expect(tabs).toEqual([
            ['Загрузки2', '/moderation/uploads'],
            ['Заявки3', '/moderation/requests'],
        ]);
    });

    it('holds a link to the requests until their answer comes, and keeps it', () => {
        const Where: React.FC = () => <output>{useLocation().pathname}</output>;
        const tree = () => (
            <MemoryRouter initialEntries={['/moderation/requests']}>
                <Routes>
                    <Route path="/moderation/*" element={<ModerationPage />} />
                </Routes>
                <Where />
            </MemoryRouter>
        );
        state.uploads = { available: true, changed: false, pending: '2' };
        state.requests = { available: false, known: false, queue: undefined };
        const { rerender } = render(tree());
        expect(screen.getByRole('status')).toHaveTextContent('/moderation/requests');
        expect(screen.queryByText('uploads queue')).not.toBeInTheDocument();

        state.requests = { available: true, known: true, queue: 3 };
        rerender(tree());
        expect(screen.getByRole('status')).toHaveTextContent('/moderation/requests');
        expect(screen.getByRole('tab', { name: /Открытые/ })).toBeInTheDocument();
    });

    it('sends a link to the requests to the uploads once the requests are known closed', () => {
        const Where: React.FC = () => <output>{useLocation().pathname}</output>;
        state.uploads = { available: true, changed: false, pending: '2' };
        state.requests = { available: false, known: true, queue: undefined };
        render(
            <MemoryRouter initialEntries={['/moderation/requests']}>
                <Routes>
                    <Route path="/moderation/*" element={<ModerationPage />} />
                </Routes>
                <Where />
            </MemoryRouter>,
        );
        expect(screen.getByRole('status')).toHaveTextContent('/moderation/uploads');
        expect(screen.getByText('uploads queue')).toBeInTheDocument();
    });

    it('opens on requests when only they are open, and is not found when neither is', () => {
        state.requests = { available: true, known: true, queue: 0 };
        state.uploads = { available: false, changed: false, pending: undefined };
        const only = renderPage('/moderation');
        expect(screen.getAllByRole('link').map((tab) => tab.textContent)).toEqual(['Заявки']);
        expect(screen.getByRole('tab', { name: /Открытые/ })).toBeInTheDocument();
        only.unmount();

        state.requests = { available: false, known: true, queue: undefined };
        renderPage('/moderation/requests');
        expect(screen.getByText('not found')).toBeInTheDocument();
    });
});
