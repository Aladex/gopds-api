import React from 'react';
import { useTranslation } from 'react-i18next';

import { setCalm, useCalm } from '@/shared/lib/calm';
import { cn } from '@/shared/lib/utils';

const OPTIONS = [
    { calm: false, labelKey: 'animationOn' },
    { calm: true, labelKey: 'animationOff' },
];

const CalmChoice: React.FC = () => {
    const { t } = useTranslation();
    const calm = useCalm();

    return (
        <div
            role="group"
            aria-label={t('animation')}
            className="inline-flex items-center gap-1 text-xs"
        >
            {OPTIONS.map((option) => (
                <button
                    key={option.labelKey}
                    type="button"
                    onClick={() => setCalm(option.calm)}
                    aria-pressed={calm === option.calm}
                    className={cn(
                        'rounded px-2 py-1 transition-colors',
                        'outline-none focus-visible:ring-[3px] focus-visible:ring-focus',
                        calm === option.calm
                            ? 'bg-accent font-medium text-accent-foreground'
                            : 'text-muted-foreground hover:text-foreground',
                    )}
                >
                    {t(option.labelKey)}
                </button>
            ))}
        </div>
    );
};

export default CalmChoice;
