import React from 'react';
import { Route } from 'react-router';

import PrivateRoute from '@/app/PrivateRoute';
import TitleSetter from '@/app/TitleSetter';
import RequestsPage from '@/features/requests/RequestsPage';
import MyRequestsTab from '@/features/requests/MyRequestsTab';

/**
 * «Мам, купи»: the public list, and the reader's own requests, which are the
 * first tab of «Заявки и загрузки». Both pages 404 while requests are off.
 */
const requestsRoutes = (
    <>
        <Route
            path="/requests"
            element={
                <PrivateRoute>
                    <TitleSetter titleKey="routeTitles.requests">
                        <RequestsPage />
                    </TitleSetter>
                </PrivateRoute>
            }
        />
        <Route
            path="/requests/mine"
            element={
                <PrivateRoute>
                    <TitleSetter titleKey="routeTitles.myRequests">
                        <MyRequestsTab />
                    </TitleSetter>
                </PrivateRoute>
            }
        />
    </>
);

export default requestsRoutes;
