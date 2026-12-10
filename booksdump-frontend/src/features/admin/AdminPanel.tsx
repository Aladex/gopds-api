import React, { useEffect } from 'react';
import { Navigate, Route, Routes, useLocation, useNavigate, useParams } from 'react-router';
import { useTranslation } from 'react-i18next';

import PageTabs from '@/shared/layout/PageTabs';

import UsersTable from '@/features/admin/UsersTable';
import InvitesTable from '@/features/admin/InvitesTable';
import Duplicates from '@/features/admin/Duplicates';
import BookScanning from '@/features/admin/BookScanning';
import GenreManagement from '@/features/admin/GenreManagement';
import CuratedCollectionsList from '@/features/admin/CuratedCollections/CuratedCollectionsList';
import CuratedCollectionDetail from '@/features/admin/CuratedCollections/CuratedCollectionDetail';
import AuthorReviewDetailScreen, {
    AUTHORS_TAB,
    REVIEW_DETAIL_ROUTE,
} from '@/features/admin/AuthorReviewDetail';

/**
 * The admin sections, in the order they are shown.
 *
 * `label` is resolved at render time rather than here: a module-level t() would
 * be evaluated once, before the language is known, and never again when it
 * changes.
 */
const SECTIONS: { path: string; labelKey: string; fallback?: string }[] = [
    { path: '/admin/users', labelKey: 'users' },
    { path: '/admin/invites', labelKey: 'invites' },
    { path: '/admin/book-scanning', labelKey: 'bookScanning' },
    { path: '/admin/duplicates', labelKey: 'duplicates' },
    { path: '/admin/genres', labelKey: 'genreManagement' },
    { path: '/admin/collections', labelKey: 'curatedCollections.tab', fallback: 'Collections' },
];

/** The old section's address: the authors tab of scanning, query kept. */
export const LegacyAuthorNormalizationRedirect: React.FC = () => {
    const location = useLocation();
    const params = new URLSearchParams(location.search);
    params.set('tab', AUTHORS_TAB);
    return <Navigate to={`/admin/book-scanning?${params.toString()}`} replace />;
};

/** The old detail address: the same item on the scanning route. */
export const LegacyAuthorReviewRedirect: React.FC = () => {
    const location = useLocation();
    const { id = '' } = useParams();
    return (
        <Navigate
            to={`${REVIEW_DETAIL_ROUTE}/${encodeURIComponent(id)}${location.search}`}
            replace
        />
    );
};

const AdminSpace: React.FC = () => {
    const location = useLocation();
    const navigate = useNavigate();
    const { t } = useTranslation();

    useEffect(() => {
        if (location.pathname === '/admin') {
            navigate('/admin/users', { replace: true });
        }
    }, [location.pathname, navigate]);

    return (
        /*
          The admin is a page, not a card. It used to be one, with every screen
          putting its own cards inside it — a frame inside a frame that cost
          50px of width on every page, and a sixth of a phone's, for nothing.
          The screens below bring their own framing where the content needs it.
        */
        <div className="mx-auto flex w-full max-w-[1400px] flex-col gap-4 p-4">
            {/* The row is the shared page tabs: the uploads and moderation
                pages open with the same one. */}
            <PageTabs
                label={t('adminSections', 'Admin sections')}
                pathname={location.pathname}
                tabs={SECTIONS.map((section) => ({
                    path: section.path,
                    label: t(section.labelKey, section.fallback ?? section.labelKey),
                }))}
            />

            <Routes>
                <Route path="users" element={<UsersTable />} />
                <Route path="users/:page" element={<UsersTable />} />
                <Route path="invites" element={<InvitesTable />} />
                <Route path="book-scanning" element={<BookScanning />} />
                <Route path="book-scanning/authors/:id" element={<AuthorReviewDetailScreen />} />
                {/* The former author normalization section lives in scanning now. */}
                <Route
                    path="author-normalization"
                    element={<LegacyAuthorNormalizationRedirect />}
                />
                <Route
                    path="author-normalization/review/:id"
                    element={<LegacyAuthorReviewRedirect />}
                />
                <Route path="duplicates" element={<Duplicates />} />
                <Route path="genres" element={<GenreManagement />} />
                <Route path="collections" element={<CuratedCollectionsList />} />
                <Route path="collections/page/:page" element={<CuratedCollectionsList />} />
                <Route path="collections/:id" element={<CuratedCollectionDetail />} />
                <Route path="*" element={<Navigate to="/admin/users" />} />
            </Routes>
        </div>
    );
};

export default AdminSpace;
