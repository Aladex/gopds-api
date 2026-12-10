import React from 'react';
import { useTranslation } from 'react-i18next';
import { Check, Clock, ShoppingCart, Truck } from 'lucide-react';

import { Badge } from '@/shared/ui/badge';
import { cn } from '@/shared/lib/utils';
import type { RequestStatus } from '@/api/requests';
import { statusLabel } from '@/features/requests/requestText';

const ICONS: Partial<Record<RequestStatus, React.ElementType>> = {
    waiting: Clock,
    claimed: ShoppingCart,
    bought: Truck,
    appeared: Check,
};

/**
 * RequestStatusChip is a request's step as the reader's list names it: the
 * uploads' chip, so the two tabs of one page speak alike. Filled once the
 * book is here; red where it will not be.
 */
const RequestStatusChip: React.FC<{ status: RequestStatus }> = ({ status }) => {
    const { t } = useTranslation();
    const Icon = ICONS[status];
    return (
        <Badge
            variant={status === 'appeared' ? 'default' : 'secondary'}
            className={cn(
                'h-6 gap-1.5 px-2.5 text-[13px] font-normal',
                status === 'not_possible' && 'bg-destructive/10 text-destructive',
            )}
        >
            {Icon && <Icon aria-hidden="true" />}
            {statusLabel(t, status)}
        </Badge>
    );
};

export default RequestStatusChip;
