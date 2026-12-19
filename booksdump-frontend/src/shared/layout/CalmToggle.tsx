import React from 'react';
import { useTranslation } from 'react-i18next';

import { setCalm, useCalm } from '@/shared/lib/calm';
import { cn } from '@/shared/lib/utils';

const CalmToggle: React.FC<{ className?: string }> = ({ className }) => {
    const { t } = useTranslation();
    const calm = useCalm();

    return (
        <button
            type="button"
            aria-pressed={calm}
            onClick={() => setCalm(!calm)}
            className={cn(
                'rounded px-2 py-1 text-xs',
                'outline-none transition-colors focus-visible:ring-[3px] focus-visible:ring-focus',
                calm
                    ? 'bg-accent font-medium text-accent-foreground'
                    : 'text-muted-foreground hover:text-foreground',
                className,
            )}
        >
            {t('noAnimation')}
        </button>
    );
};

export default CalmToggle;
