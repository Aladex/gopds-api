import React from 'react';
import { Navigate, Route, Routes, useLocation, useParams } from 'react-router';
import { useTranslation } from 'react-i18next';

import PageTabs from '@/shared/layout/PageTabs';
import ModerationQueue, { MODERATION_UPLOADS_PATH } from '@/features/moderation/ModerationQueue';
import ModerationDetail from '@/features/moderation/ModerationDetail';
import { useUploadsAccess } from '@/features/uploads/uploadsAccess';

/**
 * ModerationPage is the moderators' page: a heading and the page tabs, one
 * per thing moderated. Uploads is the only tab today; book requests add
 * theirs beside it, as one more entry and one more route, without moving
 * this one. While uploads are closed the server answers 404 to the whole
 * moderation API, and so does this page.
 */
/** One detail per upload: a link to another upload starts it afresh. */
const DetailByID: React.FC = () => {
    const { id } = useParams();
    return <ModerationDetail key={id} />;
};

const ModerationPage: React.FC = () => {
    const { t } = useTranslation();
    const { pathname } = useLocation();
    const access = useUploadsAccess();

    if (access.available === false) {
        return <Navigate to="/404" replace />;
    }

    return (
        <div className="mx-auto flex w-full max-w-[1400px] flex-col gap-4 p-4">
            <h1 className="text-xl leading-7 font-semibold">{t('moderation.title')}</h1>
            <PageTabs
                label={t('uploads.tabsLabel')}
                pathname={pathname}
                tabs={[
                    {
                        path: MODERATION_UPLOADS_PATH,
                        label: t('moderation.tab'),
                        count: access.pending,
                    },
                ]}
            />
            <Routes>
                <Route path="uploads" element={<ModerationQueue />} />
                <Route path="uploads/:id" element={<DetailByID />} />
                <Route path="*" element={<Navigate to={MODERATION_UPLOADS_PATH} replace />} />
            </Routes>
        </div>
    );
};

export default ModerationPage;
