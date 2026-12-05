import React, { useState } from 'react';
import { useTranslation } from 'react-i18next';
import { Lock, Mail, Ticket, User } from 'lucide-react';

import * as authApi from '@/api/auth';
import { isApiError } from '@/api/errors';
import { passwordTooShort } from '@/shared/lib/passwordPolicy';
import CenteredBox from '@/features/auth/CenteredBox';
import { AuthField, AuthForm, BackToLogin } from '@/features/auth/AuthForm';
import ActivationResend from '@/features/auth/ActivationResend';

const Registration: React.FC = () => {
    const [username, setUsername] = useState('');
    const [password, setPassword] = useState('');
    const [email, setEmail] = useState('');
    const [invite, setInvite] = useState('');
    const [regError, setRegError] = useState('');
    const [isRegistered, setIsRegistered] = useState(false);
    const { t } = useTranslation();

    // Derived, not mirrored into state: an effect recomputing this could only
    // ever agree with the render that follows it. An empty password is short,
    // so it needs no case of its own.
    const isFormValid =
        username !== '' && email !== '' && invite !== '' && !passwordTooShort(password);

    // The login and address as the server stores them: the typed values minus
    // the padding a person cannot see. Everything after a successful
    // registration — the address on the success screen, the login the resend
    // proves ownership with — speaks these, so it names the account that was
    // created rather than the string in the inputs. The password is never
    // trimmed: its spaces are characters someone chose.
    const trimmedUsername = username.trim();
    const trimmedEmail = email.trim();

    const handleRegister = async (event: React.FormEvent<HTMLFormElement>) => {
        event.preventDefault();
        setRegError('');

        try {
            await authApi.register({
                username: trimmedUsername,
                email: trimmedEmail,
                password,
                invite,
            });
            setIsRegistered(true);
        } catch (error) {
            const errorMessages: Record<string, string> = {
                bad_invite: t('badInvite'),
                bad_username: t('badUsername'),
                bad_email: t('badEmail'),
                bad_password: t('badPassword'),
                // The older server answers one code for every field.
                bad_form: t('badForm'),
                user_exists: t('userExists'),
                'CSRF token invalid': t('csrfTokenInvalid'),
            };
            const body = isApiError(error)
                ? (error.body as { error?: string; message?: string } | undefined)
                : undefined;
            setRegError(
                errorMessages[body?.error ?? ''] ||
                    errorMessages[body?.message ?? ''] ||
                    t('registrationError'),
            );
        }
    };

    // Nothing is left to fill in once the mail is out, so the form goes rather
    // than sitting there inviting a second account. The trimmed credentials
    // are the ones the account was created with, so they are what proves the
    // mailbox is theirs if the link has to be sent again.
    if (isRegistered) {
        return (
            <CenteredBox>
                <div className="flex flex-col gap-4">
                    <p className="text-center">{t('registrationSentTo', { email: trimmedEmail })}</p>
                    <ActivationResend
                        username={trimmedUsername}
                        password={password}
                        prompt={t('activationNotArrived')}
                        centered
                    />
                    <div className="flex items-center">
                        <BackToLogin />
                    </div>
                </div>
            </CenteredBox>
        );
    }

    return (
        <CenteredBox>
            <AuthForm
                title={t('registration')}
                error={regError}
                onSubmit={handleRegister}
                submitLabel={t('registerButton')}
                submitDisabled={!isFormValid}
                secondaryAction={<BackToLogin />}
            >
                <AuthField
                    id="registration-username"
                    name="username"
                    label={t('usernameRegistration')}
                    icon={User}
                    autoComplete="username"
                    value={username}
                    onChange={setUsername}
                />
                <AuthField
                    id="registration-email"
                    name="email"
                    label={t('email')}
                    icon={Mail}
                    type="email"
                    autoComplete="email"
                    value={email}
                    onChange={setEmail}
                />
                {/*
                  new-password, not password: it is what makes a manager offer
                  to generate one and then save it, instead of trying to fill an
                  existing account's secret into a brand new account.
                */}
                <AuthField
                    id="registration-password"
                    name="new-password"
                    label={t('password')}
                    icon={Lock}
                    type="password"
                    autoComplete="new-password"
                    value={password}
                    onChange={setPassword}
                    hint={t('passwordMinimum')}
                />
                <AuthField
                    id="registration-invite"
                    name="invite"
                    label={t('inviteCode')}
                    icon={Ticket}
                    autoComplete="off"
                    value={invite}
                    onChange={setInvite}
                />
            </AuthForm>
        </CenteredBox>
    );
};

export default Registration;
