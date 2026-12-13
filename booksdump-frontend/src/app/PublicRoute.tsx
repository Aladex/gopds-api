// src/components/PublicRoute.tsx
import React from 'react';
import { Outlet, Navigate, useSearchParams } from 'react-router';
import { useAuth } from '@/context/AuthContext';
import { safeNext } from '@/features/auth/nextAddress';

const PublicRoute: React.FC = () => {
    const { isAuthenticated } = useAuth();
    const [searchParams] = useSearchParams();

    if (isAuthenticated) {
        // Nothing here for a signed-in reader. Where they were going — when
        // the address names somewhere on this site — is where they go.
        return <Navigate to={safeNext(searchParams.get('next'))} replace />;
    }

    return <Outlet />;
};

export default PublicRoute;
