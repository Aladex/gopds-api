import React from 'react';
import { Route } from 'react-router';
import PrivateRoute from '@/app/PrivateRoute';
import BooksList from '@/features/catalogue/BooksList';
import TitleSetter from '@/app/TitleSetter';
import BookPage from '@/app/routes/BookPage';
import SearchPage from '@/app/routes/SearchPage';
import OpdsInfo from '@/features/opds/OpdsInfo';
import ListLayout from '@/app/ListLayout';
import CollectionsList from '@/features/collections/CollectionsList';
import CollectionView from '@/features/collections/CollectionView';

const privateRoutes = (
    <>
        <Route
            path="/"
            element={
                <PrivateRoute>
                    <ListLayout />
                </PrivateRoute>
            }
        >
            <Route
                path="/books/page/:page"
                element={
                    <TitleSetter titleKey="routeTitles.books">
                        <BooksList />
                    </TitleSetter>
                }
            />
            <Route
                path="/books/favorite/:page"
                element={
                    <TitleSetter titleKey="favoriteTitles.books">
                        <BooksList />
                    </TitleSetter>
                }
            />
            <Route
                path="/books/users/favorites/:page"
                element={
                    <TitleSetter titleKey="otherUserFavorites.books">
                        <BooksList />
                    </TitleSetter>
                }
            />
            <Route
                path="/author/:id"
                element={
                    <TitleSetter titleKey="routeByAuthor.books">
                        <BooksList />
                    </TitleSetter>
                }
            />
            <Route
                path="/books/find/category/:id/:page"
                element={
                    <TitleSetter titleKey="routeByCategory.books">
                        <BooksList />
                    </TitleSetter>
                }
            />
            <Route
                path="/books/find/genre/:id/:page"
                element={
                    <TitleSetter titleKey="routeByGenre.books">
                        <BooksList />
                    </TitleSetter>
                }
            />
            <Route path="/search" element={<SearchPage />} />
            {/*
              A book's own page. It names the tab itself — the book's title —
              so it takes no TitleSetter; the frame and the list's column are
              the lists' own, with the line above them quiet on this address.
            */}
            <Route path="/books/book/:id" element={<BookPage />} />
            <Route
                path="/collections"
                element={
                    <TitleSetter titleKey="publicCollections.title">
                        <CollectionsList />
                    </TitleSetter>
                }
            />
            <Route
                path="/collections/page/:page"
                element={
                    <TitleSetter titleKey="publicCollections.title">
                        <CollectionsList />
                    </TitleSetter>
                }
            />
            <Route
                path="/collections/:id/page/:page"
                element={
                    <TitleSetter titleKey="publicCollections.title">
                        <CollectionView />
                    </TitleSetter>
                }
            />
        </Route>
        <Route
            path="/catalog"
            element={
                <PrivateRoute>
                    <OpdsInfo />
                </PrivateRoute>
            }
        />
    </>
);

export default privateRoutes;
