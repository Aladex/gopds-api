import React from 'react';
import { Navigate, Route, useParams } from 'react-router';

import PrivateRoute from '@/app/PrivateRoute';
import TitleSetter from '@/app/TitleSetter';
import ModerationPage from '@/features/moderation/ModerationPage';
import UploadsPage from '@/features/uploads/UploadsPage';
import { catalogBookPath } from '@/features/uploads/uploadText';

/**
 * BookAddress is the address the site's emails give one book,
 * /books/book/<id> (an approved upload, a request that appeared): the list
 * pinned to that book.
 */
export const BookAddress: React.FC = () => {
    const { id = '' } = useParams();
    const book = Number.parseInt(id, 10);
    return (
        <Navigate to={Number.isFinite(book) && book > 0 ? catalogBookPath(book) : '/404'} replace />
    );
};

const uploadsRoutes = (
    <>
        <Route
            path="/uploads"
            element={
                <PrivateRoute>
                    <TitleSetter titleKey="routeTitles.uploads">
                        <UploadsPage />
                    </TitleSetter>
                </PrivateRoute>
            }
        />
        <Route
            path="/moderation/*"
            element={
                <PrivateRoute requireModerator>
                    <TitleSetter titleKey="routeTitles.moderation">
                        <ModerationPage />
                    </TitleSetter>
                </PrivateRoute>
            }
        />
        <Route path="/books/book/:id" element={<BookAddress />} />
    </>
);

export default uploadsRoutes;
