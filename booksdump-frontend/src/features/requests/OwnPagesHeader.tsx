import React from 'react';
import { useLocation } from 'react-router';
import { useTranslation } from 'react-i18next';

import PageTabs, { type PageTab } from '@/shared/layout/PageTabs';
import { useRequestsAvailable } from '@/features/requests/useRequestsAvailable';
import { useUploadsAccess } from '@/features/uploads/uploadsAccess';

export const MY_REQUESTS_PATH = '/requests/mine';
const UPLOADS_PATH = '/uploads';

/**
 * OwnPagesHeader is the heading the reader's own pages share (mockup s7):
 * «Заявки и загрузки» with a tab for each, and only the half that is open
 * when one of the two features is closed to this reader.
 */
const OwnPagesHeader: React.FC = () => {
    const { t } = useTranslation();
    const { pathname } = useLocation();
    const requests = useRequestsAvailable().available;
    const uploads = useUploadsAccess().available === true;

    const tabs: PageTab[] = [];
    if (requests) tabs.push({ path: MY_REQUESTS_PATH, label: t('requests.mine.tab') });
    if (uploads) tabs.push({ path: UPLOADS_PATH, label: t('uploads.tab') });

    const title =
        requests && uploads
            ? t('requests.mine.pageTitle')
            : requests
              ? t('requests.mine.onlyTitle')
              : t('uploads.title');

    return (
        <>
            <h1 className="m-0 text-xl leading-7 font-semibold">{title}</h1>
            <PageTabs label={t('uploads.tabsLabel')} pathname={pathname} tabs={tabs} />
        </>
    );
};

export default OwnPagesHeader;
