import React from 'react';
import { Route } from 'react-router';

import PrivateRoute from '@/app/PrivateRoute';
import TitleSetter from '@/app/TitleSetter';
import ModerationPage from '@/features/moderation/ModerationPage';
import UploadsPage from '@/features/uploads/UploadsPage';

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
    </>
);

export default uploadsRoutes;
