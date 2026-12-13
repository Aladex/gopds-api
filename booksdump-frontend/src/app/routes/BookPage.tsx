import React from 'react';
import { Navigate, useParams } from 'react-router';

import BooksList from '@/features/catalogue/BooksList';

/**
 * A book's id as the address spells it: a whole number above zero, and
 * nothing else. parseInt would take «12abc» for book 12.
 */
const BOOK_ID = /^[1-9]\d*$/;

/**
 * BookPage is one book's own page, /books/book/<id> — the address the site's
 * mails give a book, and the one every card's title links to. It is the
 * book's card alone, opened, with every action the card has in the feed:
 * BooksList, which reads this address the way it reads every other and asks
 * for the book as the list pinned to one book always has.
 *
 * The id is read strictly. Whatever is not a book's id is not a page: the
 * site's 404 answers it, and nothing is asked of the server.
 */
const BookPage: React.FC = () => {
    const { id = '' } = useParams<{ id: string }>();
    if (!BOOK_ID.test(id)) {
        return <Navigate to="/404" replace />;
    }

    // Keyed by the book: from one book's page straight to another's the route
    // is the same, and the page starts over rather than carrying anything of
    // the book it left.
    return <BooksList key={id} />;
};

export default BookPage;
