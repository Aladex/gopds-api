import React from 'react';
import { Navigate, Route, Routes, useLocation, useParams } from 'react-router';
import { useTranslation } from 'react-i18next';

import PageTabs, { type PageTab } from '@/shared/layout/PageTabs';
import ModerationQueue, { MODERATION_UPLOADS_PATH } from '@/features/moderation/ModerationQueue';
import ModerationDetail from '@/features/moderation/ModerationDetail';
import RequestQueue, { MODERATION_REQUESTS_PATH } from '@/features/moderation/RequestQueue';
import { useUploadsAccess } from '@/features/uploads/uploadsAccess';
import { useRequestsAvailable } from '@/features/requests/useRequestsAvailable';
import { CONTENT_COLUMN } from '@/shared/layout/breakpoints';
import { cn } from '@/shared/lib/utils';

/** One detail per upload: a link to another upload starts it afresh. */
const DetailByID: React.FC = () => {
    const { id } = useParams();
    return <ModerationDetail key={id} />;
};

/**
 * ModerationPage is the moderators' page: a heading and the page tabs, one
 * per thing moderated, uploads and book requests. Each feature stands alone:
 * its tab is there while the server has it open to this moderator, and the
 * page is not found only when neither is.
 */
const ModerationPage: React.FC = () => {
    const { t } = useTranslation();
    const { pathname } = useLocation();
    const uploads = useUploadsAccess();
    const requests = useRequestsAvailable();

    // Uploads closed is a server's answer; requests, until they answer, are not
    // known and keep their tab out without sending the page away.
    const uploadsOpen = uploads.available !== false;
    if (!uploadsOpen && requests.known && !requests.available) {
        return <Navigate to="/404" replace />;
    }

    const tabs: PageTab[] = [];
    if (uploadsOpen) {
        tabs.push({
            path: MODERATION_UPLOADS_PATH,
            label: t('moderation.tab'),
            count: uploads.pending,
        });
    }
    if (requests.available) {
        tabs.push({
            path: MODERATION_REQUESTS_PATH,
            label: t('moderation.requestsTab'),
            count: requests.queue ? String(requests.queue) : undefined,
        });
    }
    const first = uploadsOpen ? MODERATION_UPLOADS_PATH : MODERATION_REQUESTS_PATH;

    return (
        // The site's content column, so the page lines up with the section row;
        // the admin panel keeps its own wider one.
        <div className="p-4">
            <div className={cn(CONTENT_COLUMN, 'flex flex-col gap-4')}>
                <h1 className="text-xl leading-7 font-semibold">{t('moderation.title')}</h1>
                <PageTabs label={t('uploads.tabsLabel')} pathname={pathname} tabs={tabs} />
                <Routes>
                    {uploadsOpen && <Route path="uploads" element={<ModerationQueue />} />}
                    {uploadsOpen && <Route path="uploads/:id" element={<DetailByID />} />}
                    {/* A link to the requests waits for their answer, rather than
                    landing on the uploads before the server has said. */}
                    {(requests.available || !requests.known) && (
                        <Route
                            path="requests"
                            element={requests.available ? <RequestQueue /> : null}
                        />
                    )}
                    <Route path="*" element={<Navigate to={first} replace />} />
                </Routes>
            </div>
        </div>
    );
};

export default ModerationPage;
