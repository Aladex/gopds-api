import React, { useEffect, useState } from 'react';
import { useTranslation } from 'react-i18next';

import { Button } from '@/shared/ui/button';
import { BouncingDots } from '@/shared/ui/bouncing-dots';
import * as authApi from '@/api/auth';
import { isApiError } from '@/api/errors';

/** How long the button rests after an email went out, as the server's minute limit. */
const SENT_COOLDOWN_SECONDS = 60;
/** The day limit's wait when the server did not say: the whole window. */
const DAY_FALLBACK_SECONDS = 24 * 60 * 60;

type Outcome = 'idle' | 'sending' | 'sent' | 'minute' | 'day' | 'active' | 'failed';

const OUTCOME_KEYS: Partial<Record<Outcome, string>> = {
    sent: 'activationResent',
    minute: 'activationResendMinute',
    day: 'activationResendDay',
    active: 'activationResendAlreadyActive',
    failed: 'activationResendFailed',
};

type LimitBody = { limit?: string; retry_after?: number };

type ActivationResendProps = {
    /** The credentials already typed in the form; the password proves the mailbox is theirs. */
    username: string;
    password: string;
    /** A short question before the button, such as "Didn't get it?". */
    prompt?: string;
    /** Centre the row and the result line, for a screen whose text is centred. */
    centered?: boolean;
};

/**
 * ActivationResend is the "send again" button for an account whose address is
 * not confirmed yet, shared by the sign-in screen and the registration success
 * screen. It says what happened in one line under itself and rests for as
 * long as the server will refuse another email anyway.
 */
const ActivationResend: React.FC<ActivationResendProps> = ({
    username,
    password,
    prompt,
    centered = false,
}) => {
    const { t } = useTranslation();
    const [outcome, setOutcome] = useState<Outcome>('idle');
    const [cooldown, setCooldown] = useState(0);

    useEffect(() => {
        if (cooldown <= 0) {
            return;
        }
        const timer = setTimeout(() => {
            setCooldown(0);
            // The day's refusal is over once its wait is; the button is back
            // and the line saying "tomorrow" would only contradict it.
            setOutcome((current) => (current === 'day' ? 'idle' : current));
        }, cooldown * 1000);
        return () => clearTimeout(timer);
    }, [cooldown]);

    const resend = async () => {
        setOutcome('sending');
        try {
            await authApi.resendActivation({ username, password });
            setOutcome('sent');
            setCooldown(SENT_COOLDOWN_SECONDS);
        } catch (error) {
            if (isApiError(error) && error.status === 429) {
                const body = (error.body ?? {}) as LimitBody;
                const wait = Number(body.retry_after ?? error.responseHeaders?.get('Retry-After'));
                // The per-IP limiter names no limit; its window is a minute too.
                const day = body.limit === 'day';
                setOutcome(day ? 'day' : 'minute');
                setCooldown(wait > 0 ? wait : day ? DAY_FALLBACK_SECONDS : SENT_COOLDOWN_SECONDS);
                return;
            }
            if (isApiError(error) && error.status === 409) {
                setOutcome('active');
                return;
            }
            setOutcome('failed');
        }
    };

    const disabled = outcome === 'sending' || cooldown > 0;
    const resultKey = OUTCOME_KEYS[outcome];

    return (
        <div
            className={`flex flex-col gap-2 text-sm ${centered ? 'items-center text-center' : ''}`}
        >
            <div className="flex flex-wrap items-center gap-x-3 gap-y-2">
                {prompt && <span className="text-muted-foreground">{prompt}</span>}
                <Button
                    type="button"
                    variant="outline"
                    size="sm"
                    disabled={disabled}
                    onClick={resend}
                >
                    {outcome === 'sending' && <BouncingDots />}
                    {t('activationResend')}
                </Button>
            </div>
            {/* Always mounted, so a screen reader hears the result when it lands. */}
            <p
                role="status"
                className={outcome === 'failed' ? 'text-destructive' : 'text-muted-foreground'}
            >
                {resultKey ? t(resultKey) : ''}
            </p>
        </div>
    );
};

export default ActivationResend;
