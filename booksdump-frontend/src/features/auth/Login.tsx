import React, { useState, useEffect } from 'react';
import { useNavigate, useSearchParams } from 'react-router';
import { useTranslation } from 'react-i18next';
import { Lock, User } from 'lucide-react';

import { Button } from '@/shared/ui/button';
import { useAuth } from '@/context/AuthContext';
import * as authApi from '@/api/auth';
import { isApiError } from '@/api/errors';
import CenteredBox from '@/features/auth/CenteredBox';
import { AuthField, AuthForm } from '@/features/auth/AuthForm';
import ActivationResend from '@/features/auth/ActivationResend';
import { loginErrorKey, pickTagline, replaceExclamations } from '@/features/auth/leprosorium';
import { safeNext } from '@/features/auth/nextAddress';

const Login: React.FC = () => {
    const [username, setUsername] = useState('');
    const [password, setPassword] = useState('');
    const { t, i18n } = useTranslation();
    const { setUser, isAuthenticated, isLoaded } = useAuth();
    const navigate = useNavigate();
    const [searchParams] = useSearchParams();
    // Where the visitor was sent to the login screen from, when that is an
    // address on this site; the catalogue's first page otherwise.
    const afterLogin = safeNext(searchParams.get('next'));
    const [loginError, setLoginError] = useState('');
    // Set when the right password met an unconfirmed account: the error line
    // then offers to send the link again, for exactly these credentials.
    const [unconfirmed, setUnconfirmed] = useState(false);
    // One tagline per visit. The draw is kept rather than the line, so
    // switching the interface language mid-visit gives the same line in the
    // other language instead of a new one.
    const [draw] = useState(Math.random);

    // Redirect if user is already authenticated. In place of the login entry,
    // so that Back from wherever it goes does not land on the form again.
    useEffect(() => {
        if (isLoaded && isAuthenticated) {
            navigate(afterLogin, { replace: true });
        }
    }, [isAuthenticated, isLoaded, navigate, afterLogin]);

    // Don't render the form if user is authenticated or still loading
    if (!isLoaded || isAuthenticated) {
        return null;
    }

    const handleLogin = async (event: React.FormEvent<HTMLFormElement>) => {
        event.preventDefault();

        // The submit button stays enabled on purpose: a disabled button gives a
        // reader nothing to press and no reason why, whereas submitting says it.
        if (!username || !password) {
            setLoginError(t('usernameAndPasswordRequired'));
            return;
        }

        setLoginError('');
        setUnconfirmed(false);

        try {
            const userData = await authApi.login({ username, password });

            // The login response already carries the account, so there is no
            // reason to ask the server who just signed in.
            setUser({
                username: userData.username,
                first_name: userData.first_name,
                last_name: userData.last_name,
                is_superuser: userData.is_superuser,
                books_lang: userData.books_lang,
                have_favs: userData.have_favs,
            });
            // In place of the login entry, so that the way back leads to
            // where the visitor was before the login screen, not onto it.
            navigate(afterLogin, { replace: true });
        } catch (error) {
            if (isApiError(error) && error.status === 403) {
                const body = error.body as { message?: string; email?: string } | undefined;
                if (body?.message === 'user not active') {
                    setUnconfirmed(true);
                    setLoginError(
                        body.email
                            ? t('emailNotConfirmed', { email: body.email })
                            : t('emailNotConfirmedNoAddress'),
                    );
                    return;
                }
                setLoginError(t(loginErrorKey(body?.message)));
                return;
            }
            console.error('Error logging in:', error);
        }
    };

    // The notice is about the credentials it was given; once either field
    // changes it no longer is, so it goes.
    const editCredentials = (apply: () => void) => {
        apply();
        if (unconfirmed) {
            setUnconfirmed(false);
            setLoginError('');
        }
    };

    return (
        <CenteredBox>
            <AuthForm
                title={t('welcomeBack')}
                subtitle={pickTagline(i18n.language, () => draw)}
                error={loginError}
                errorAction={
                    unconfirmed && <ActivationResend username={username} password={password} />
                }
                onSubmit={handleLogin}
                submitLabel={t('loginButton')}
                secondaryAction={
                    // Registration is invite-only, but it is no secret: the
                    // way there sits beside the forgotten password, in the
                    // same quiet style, rather than behind an easter egg.
                    <div className="flex w-full justify-between">
                        <Button
                            type="button"
                            variant="link"
                            size="sm"
                            onClick={() => navigate('/forgot-password')}
                            className="h-auto p-0 text-xs text-muted-foreground hover:text-foreground"
                        >
                            {t('forgotPassword')}
                        </Button>
                        <Button
                            type="button"
                            variant="link"
                            size="sm"
                            onClick={() => navigate('/registration')}
                            className="h-auto p-0 text-xs text-muted-foreground hover:text-foreground"
                        >
                            {t('registration')}
                        </Button>
                    </div>
                }
            >
                <AuthField
                    id="login-username"
                    name="username"
                    label={t('username')}
                    icon={User}
                    autoComplete="username"
                    value={username}
                    // The blog's parser, applied as the reader types.
                    onChange={(value) =>
                        editCredentials(() => setUsername(replaceExclamations(value)))
                    }
                />
                <AuthField
                    id="login-password"
                    name="password"
                    label={t('password')}
                    icon={Lock}
                    type="password"
                    autoComplete="current-password"
                    value={password}
                    onChange={(value) => editCredentials(() => setPassword(value))}
                />
            </AuthForm>
        </CenteredBox>
    );
};

export default Login;
