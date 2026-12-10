import React from 'react';
import { act, render, screen, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { MemoryRouter } from 'react-router';

import i18n from '@/app/i18n';
import * as requestsApi from '@/api/requests';
import NotFoundActions, { SearchTail } from '@/features/catalogue/NotFoundActions';
import { publicRequest, summary } from '@/features/requests/__tests__/fixtures';

vi.mock('@/api/requests', async (importOriginal) => ({
    ...(await importOriginal<typeof import('@/api/requests')>()),
    lookup: vi.fn(),
    vote: vi.fn(),
}));

const state = vi.hoisted(() => ({
    requests: { available: false, known: true, summary: undefined as unknown },
    uploads: { available: undefined as boolean | undefined, changed: false },
}));
vi.mock('@/features/requests/useRequestsAvailable', () => ({
    useRequestsAvailable: () => state.requests,
    refreshRequestsAccess: vi.fn(),
}));
vi.mock('@/features/uploads/uploadsAccess', () => ({
    useUploadsAccess: () => state.uploads,
}));
vi.mock('@/features/requests/RequestSheet', () => ({
    default: ({ open, query }: { open: boolean; query?: string }) =>
        open ? <div role="dialog" aria-label={`request sheet: ${query ?? ''}`} /> : null,
}));
vi.mock('@/features/uploads/UploadSheet', () => ({
    default: ({ open, forRequest }: { open: boolean; forRequest?: { title: string } | null }) =>
        open ? (
            <div
                role="dialog"
                aria-label={`upload sheet${forRequest ? `: ${forRequest.title}` : ''}`}
            />
        ) : null,
}));
vi.mock('sonner', () => ({ toast: { success: vi.fn(), error: vi.fn() } }));

const api = vi.mocked(requestsApi);

const set = (requests: boolean, uploads: boolean) => {
    state.requests = {
        available: requests,
        known: true,
        summary: requests ? summary() : undefined,
    };
    state.uploads = { available: uploads ? true : undefined, changed: false };
};

const at = (path: string, node: React.ReactElement) =>
    render(<MemoryRouter initialEntries={[path]}>{node}</MemoryRouter>);

const SEARCH =
    '/search?q=%D0%BE%D0%BA%D0%BA%D1%83%D0%BB%D1%8C%D1%82%D1%82%D1%80%D0%B5%D0%B3%D0%B5%D1%80&type=books';

describe('NotFoundActions', () => {
    beforeEach(async () => {
        vi.clearAllMocks();
        api.lookup.mockResolvedValue({ items: [] });
        await act(() => i18n.changeLanguage('ru'));
    });

    it('offers both actions with both features open', async () => {
        set(true, true);
        at(SEARCH, <NotFoundActions />);
        await vi.waitFor(() => expect(api.lookup).toHaveBeenCalledTimes(1));
        expect(
            screen.getByText(
                'Если книги нет совсем, её можно попросить купить для библиотеки или загрузить свой файл.',
            ),
        ).toBeInTheDocument();
        await userEvent.click(screen.getByRole('button', { name: 'Попросить купить' }));
        expect(
            screen.getByRole('dialog', { name: 'request sheet: оккульттрегер' }),
        ).toBeInTheDocument();
        await userEvent.click(screen.getByRole('button', { name: 'Загрузить файл' }));
        expect(screen.getByRole('dialog', { name: 'upload sheet' })).toBeInTheDocument();
    });

    it('offers only the upload with requests closed, and never asks about requests', async () => {
        set(false, true);
        at(SEARCH, <NotFoundActions />);
        expect(screen.getByRole('button', { name: 'Загрузить файл' })).toBeInTheDocument();
        expect(screen.queryByRole('button', { name: 'Попросить купить' })).toBeNull();
        expect(
            screen.getByText('Если книги нет совсем, можно загрузить свой файл.'),
        ).toBeInTheDocument();
        await act(() => new Promise((resolve) => setTimeout(resolve, 400)));
        expect(api.lookup).not.toHaveBeenCalled();
    });

    it('offers only «Попросить купить» with uploads closed', async () => {
        set(true, false);
        at(SEARCH, <NotFoundActions />);
        expect(await screen.findByRole('button', { name: 'Попросить купить' })).toBeInTheDocument();
        expect(screen.queryByRole('button', { name: 'Загрузить файл' })).toBeNull();
        expect(
            screen.getByText('Если книги нет совсем, её можно попросить купить для библиотеки.'),
        ).toBeInTheDocument();
    });

    it('adds nothing and asks nothing with both closed', async () => {
        set(false, false);
        const { container } = at(SEARCH, <NotFoundActions />);
        expect(container).toBeEmptyDOMElement();
        await act(() => new Promise((resolve) => setTimeout(resolve, 400)));
        expect(api.lookup).not.toHaveBeenCalled();
    });

    it('shows the request already asked for instead of the pair, once per query', async () => {
        set(true, true);
        api.lookup.mockResolvedValue({ items: [publicRequest({ voters: 4 })] });
        const view = at(SEARCH, <NotFoundActions />);

        expect(await screen.findByText('Эту книгу уже просили купить')).toBeInTheDocument();
        const block = screen.getByRole('group', { name: 'Эту книгу уже просили купить' });
        expect(within(block).getByText('Оккульттрегер')).toBeInTheDocument();
        expect(within(block).getByText('ждут 4')).toBeInTheDocument();
        expect(within(block).getByRole('button', { name: 'Я тоже жду' })).toBeInTheDocument();
        await userEvent.click(within(block).getByRole('button', { name: 'У меня есть файл' }));
        expect(
            screen.getByRole('dialog', { name: 'upload sheet: Оккульттрегер' }),
        ).toBeInTheDocument();
        expect(api.lookup).toHaveBeenCalledWith('оккульттрегер', expect.anything());

        expect(screen.queryByText(/Если книги нет совсем/)).toBeNull();
        const notThis = screen.getByText(/Это не она\?/);
        await userEvent.click(within(notThis).getByRole('button', { name: 'Попросить купить' }));
        expect(
            screen.getByRole('dialog', { name: 'request sheet: оккульттрегер' }),
        ).toBeInTheDocument();
        expect(within(notThis).getByRole('button', { name: 'загрузить файл' })).toBeInTheDocument();

        view.rerender(
            <MemoryRouter initialEntries={[SEARCH]}>
                <NotFoundActions />
            </MemoryRouter>,
        );
        await act(() => new Promise((resolve) => setTimeout(resolve, 400)));
        expect(api.lookup).toHaveBeenCalledTimes(1);
    });

    it('has nothing to add outside a search with words, filtered lists included', () => {
        set(true, true);
        for (const path of [
            '/books/favorite/1',
            '/books/favorite/1?q=оккульт',
            '/collections/4/page/1?q=оккульт',
            '/author/42?q=оккульт',
        ]) {
            const { container, unmount } = at(path, <NotFoundActions />);
            expect(container).toBeEmptyDOMElement();
            unmount();
        }
    });
});

describe('SearchTail', () => {
    beforeEach(async () => {
        await act(() => i18n.changeLanguage('ru'));
    });

    const tail = () => screen.queryByRole('heading', { name: 'Нужной книги нет?' });

    it('stands under the last page of a search only', () => {
        set(true, true);
        const first = at(SEARCH, <SearchTail page={1} totalPages={3} />);
        expect(tail()).toBeNull();
        first.unmount();

        at(`${SEARCH}&page=3`, <SearchTail page={3} totalPages={3} />);
        expect(tail()).toBeInTheDocument();
        const section = tail()?.closest('section') as HTMLElement;
        expect(section).toHaveTextContent(
            'Её можно попросить купить для библиотеки или загрузить свой файл. Название из поиска подставится в форму.',
        );
    });

    it('is absent in favourites and collections, and without words', () => {
        set(true, true);
        const fav = at('/books/favorite/1?q=оккульт', <SearchTail page={1} totalPages={1} />);
        expect(tail()).toBeNull();
        fav.unmount();
        const collection = at(
            '/collections/4/page/1?q=оккульт',
            <SearchTail page={1} totalPages={1} />,
        );
        expect(tail()).toBeNull();
        collection.unmount();
        at('/search?q=&type=books', <SearchTail page={1} totalPages={1} />);
        expect(tail()).toBeNull();
    });

    it('carries only what is open, and nothing with both closed', async () => {
        set(false, true);
        const uploadsOnly = at(SEARCH, <SearchTail page={1} totalPages={1} />);
        let section = tail()?.closest('section') as HTMLElement;
        expect(
            within(section)
                .getAllByRole('button')
                .map((b) => b.textContent),
        ).toEqual(['загрузить свой файл']);
        await userEvent.click(within(section).getByRole('button', { name: 'загрузить свой файл' }));
        expect(screen.getByRole('dialog', { name: 'upload sheet' })).toBeInTheDocument();
        uploadsOnly.unmount();

        set(true, false);
        const requestsOnly = at(SEARCH, <SearchTail page={1} totalPages={1} />);
        section = tail()?.closest('section') as HTMLElement;
        expect(
            within(section)
                .getAllByRole('button')
                .map((b) => b.textContent),
        ).toEqual(['попросить купить']);
        await userEvent.click(within(section).getByRole('button', { name: 'попросить купить' }));
        expect(
            screen.getByRole('dialog', { name: 'request sheet: оккульттрегер' }),
        ).toBeInTheDocument();
        requestsOnly.unmount();

        set(false, false);
        const none = at(SEARCH, <SearchTail page={1} totalPages={1} />);
        expect(none.container).toBeEmptyDOMElement();
    });
});
