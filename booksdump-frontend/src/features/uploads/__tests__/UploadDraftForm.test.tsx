import React from 'react';
import { act, render, screen, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { MemoryRouter } from 'react-router';

import i18n from '@/app/i18n';
import UploadDraftForm from '@/features/uploads/UploadDraftForm';
import * as uploadsApi from '@/api/uploads';
import { ApiError } from '@/api/errors';
import { ownUpload } from '@/features/uploads/__tests__/fixtures';

vi.mock('@/api/uploads', async (importOriginal) => {
    const actual = await importOriginal<typeof import('@/api/uploads')>();
    return { ...actual, sendUpload: vi.fn() };
});

// The language list is the library's own, from the search bar's context.
vi.mock('@/context/SearchBarContext', () => ({
    useSearchBar: () => ({ languages: ['ru', 'en', 'uk'] }),
}));

const api = vi.mocked(uploadsApi);

const renderForm = (upload = ownUpload(), onSent = vi.fn()) => {
    render(
        <MemoryRouter>
            <UploadDraftForm upload={upload} onSent={onSent} onCancel={vi.fn()} />
        </MemoryRouter>,
    );
    return onSent;
};

const send = () => screen.getByRole('button', { name: 'Отправить на проверку' });

describe('UploadDraftForm', () => {
    beforeEach(async () => {
        vi.clearAllMocks();
        await act(() => i18n.changeLanguage('ru'));
    });

    it('shows what the file said, ready to edit', () => {
        renderForm();
        expect(screen.getByLabelText('Название')).toHaveValue('Стихи разных лет');
        expect(screen.getByLabelText('Автор 1')).toHaveValue('Николай Иванович Глазков');
        expect(screen.getByRole('combobox', { name: 'Язык' })).toHaveTextContent('Русский');
        expect(send()).toBeEnabled();
    });

    it('holds the send until the other-edition box is ticked when similar books exist', async () => {
        renderForm(
            ownUpload({
                similar_books: [
                    {
                        book_id: 9,
                        title: 'Стихи разных лет',
                        authors: 'Николай Глазков',
                        lang: 'ru',
                    },
                ],
            }),
        );
        const similar = screen.getByRole('link', { name: /Стихи разных лет, Николай Глазков/ });
        expect(similar).toHaveAttribute('href', '/books/page/1?book_id=9');
        expect(send()).toBeDisabled();

        await userEvent.click(
            screen.getByRole('checkbox', { name: 'У меня другое издание или перевод' }),
        );
        expect(send()).toBeEnabled();
    });

    it('sends the edits, keeping an untouched author as the file had it', async () => {
        const sent = ownUpload({ status: 'pending', can_edit: false });
        api.sendUpload.mockResolvedValue(sent);
        const onSent = renderForm();

        await userEvent.clear(screen.getByLabelText('Название'));
        await userEvent.type(screen.getByLabelText('Название'), 'Стихи');
        await userEvent.click(screen.getByRole('button', { name: 'Ещё автор' }));
        await userEvent.type(screen.getByLabelText('Автор 2'), 'Клайв Стейплз Льюис');
        await userEvent.type(screen.getByLabelText('Серия'), 'Библиотека поэта');
        await userEvent.type(screen.getByLabelText('Номер'), '3');
        await userEvent.click(send());

        expect(api.sendUpload).toHaveBeenCalledWith(
            '0b7d2c1e-0000-4000-8000-00000000000a',
            {
                title: 'Стихи',
                authors: [
                    { first: 'Николай', middle: 'Иванович', last: 'Глазков' },
                    { first: 'Клайв Стейплз', last: 'Льюис' },
                ],
                series: 'Библиотека поэта',
                series_number: 3,
                lang: 'ru',
                work_year: '',
            },
            false,
        );
        expect(onSent).toHaveBeenCalledWith(sent);
    });

    // The book's own year, not the edition's: a converted EPUB has none, and
    // the uploader fills it in; the file's edition year is not the form's.
    it('asks for the year the book was written, apart from the edition', async () => {
        const written = String(new Date().getFullYear() - 160);
        const edition = String(new Date().getFullYear() - 5);
        api.sendUpload.mockResolvedValue(ownUpload({ status: 'pending' }));
        renderForm(
            ownUpload({
                meta: { title: 'Записки', authors: [], lang: 'ru', year: edition },
            }),
        );

        const year = screen.getByLabelText('Год написания');
        expect(year).toHaveValue('');
        expect(screen.queryByDisplayValue(edition)).toBeNull();
        await userEvent.type(year, `${written}г.`);
        expect(year).toHaveValue(written);
        await userEvent.click(send());

        expect(api.sendUpload).toHaveBeenCalledWith(
            '0b7d2c1e-0000-4000-8000-00000000000a',
            expect.objectContaining({ work_year: written }),
            false,
        );
    });

    it('keeps the book year the file gave, or clears it', async () => {
        const written = String(new Date().getFullYear() - 90);
        api.sendUpload.mockResolvedValue(ownUpload({ status: 'pending' }));
        renderForm(
            ownUpload({
                meta: { title: 'Записки', authors: [], lang: 'ru', work_year: written },
            }),
        );
        expect(screen.getByLabelText('Год написания')).toHaveValue(written);
        await userEvent.clear(screen.getByLabelText('Год написания'));
        await userEvent.click(send());
        expect(api.sendUpload).toHaveBeenCalledWith(
            '0b7d2c1e-0000-4000-8000-00000000000a',
            expect.objectContaining({ work_year: '' }),
            false,
        );
    });

    it('says a refused book year at its field', async () => {
        api.sendUpload.mockRejectedValue(
            new ApiError('invalid', 422, {
                body: { error: 'invalid', fields: { work_year: 'not a four-digit year' } },
            }),
        );
        renderForm();
        await userEvent.click(send());
        expect(screen.getByLabelText('Год написания')).toHaveAttribute('aria-invalid', 'true');
        expect(await screen.findByText('Год — четыре цифры')).toBeInTheDocument();
    });

    it('shows the field errors of a 422 at their fields', async () => {
        api.sendUpload.mockRejectedValue(
            new ApiError('invalid', 422, {
                body: {
                    error: 'invalid',
                    fields: { title: 'required', authors: 'too many', genres: 'required' },
                },
            }),
        );
        renderForm();

        await userEvent.click(send());

        const title = screen.getByLabelText('Название');
        expect(title).toHaveAttribute('aria-invalid', 'true');
        expect(await screen.findByText('Без названия отправить нельзя')).toBeInTheDocument();
        const authors = screen.getByRole('group', { name: 'Авторы' });
        expect(within(authors).getByText('Проверьте имена авторов')).toBeInTheDocument();
        // A field the form does not edit is said above the actions.
        expect(
            screen.getByText('В файле не указан жанр, который знает библиотека'),
        ).toBeInTheDocument();
    });

    it('asks for the other-edition mark when the server does', async () => {
        api.sendUpload.mockRejectedValue(
            new ApiError('invalid', 422, {
                body: { error: 'invalid', fields: { other_edition: 'required' } },
            }),
        );
        renderForm();
        await userEvent.click(send());
        expect(
            await screen.findByText('Отметьте, если у вас другое издание или перевод'),
        ).toBeInTheDocument();
    });
});
