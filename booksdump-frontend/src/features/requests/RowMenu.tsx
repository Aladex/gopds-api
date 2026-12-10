import React, { useState } from 'react';
import { useTranslation } from 'react-i18next';
import { MoreHorizontal } from 'lucide-react';

import ListSheet, { LIST_SHEET_ROW_CLASS } from '@/shared/components/ListSheet';
import { Button } from '@/shared/ui/button';
import {
    DropdownMenu,
    DropdownMenuContent,
    DropdownMenuItem,
    DropdownMenuSeparator,
    DropdownMenuTrigger,
} from '@/shared/ui/dropdown-menu';
import { useMediaQuery } from '@/shared/hooks/useMediaQuery';
import { PHONE_QUERY } from '@/shared/layout/breakpoints';
import { cn } from '@/shared/lib/utils';

export interface RowMenuItem {
    key: string;
    label: string;
    onSelect: () => void;
    destructive?: boolean;
    /** Drawn after a separator: the moderators' items below the reader's. */
    separated?: boolean;
}

type RowMenuProps = {
    items: RowMenuItem[];
    /** What the menu is about: the list sheet's line under its title. */
    subject: string;
    className?: string;
};

/**
 * RowMenu is a row's «···»: a list sheet on a phone and a menu on a desktop,
 * the pair the uploads' download choice and the book card's admin menu use.
 */
const RowMenu: React.FC<RowMenuProps> = ({ items, subject, className }) => {
    const { t } = useTranslation();
    const isPhone = useMediaQuery(PHONE_QUERY);
    const [open, setOpen] = useState(false);
    const label = t('requests.menu');

    const trigger = (
        <Button
            variant="ghost"
            size="icon"
            aria-label={label}
            title={label}
            className={cn('shrink-0', className)}
            onClick={isPhone ? () => setOpen(true) : undefined}
        >
            <MoreHorizontal aria-hidden="true" />
        </Button>
    );

    if (isPhone) {
        return (
            <>
                {trigger}
                <ListSheet open={open} onOpenChange={setOpen} title={label} description={subject}>
                    {items.map((item) => (
                        <button
                            key={item.key}
                            type="button"
                            className={cn(
                                LIST_SHEET_ROW_CLASS,
                                item.separated && 'mt-2 border-t border-border',
                                item.destructive && 'text-destructive',
                            )}
                            onClick={() => {
                                setOpen(false);
                                item.onSelect();
                            }}
                        >
                            {item.label}
                        </button>
                    ))}
                </ListSheet>
            </>
        );
    }
    return (
        <DropdownMenu modal={false}>
            <DropdownMenuTrigger asChild>{trigger}</DropdownMenuTrigger>
            <DropdownMenuContent align="end">
                {items.map((item) => (
                    <React.Fragment key={item.key}>
                        {item.separated && <DropdownMenuSeparator />}
                        <DropdownMenuItem
                            variant={item.destructive ? 'destructive' : 'default'}
                            onSelect={item.onSelect}
                        >
                            {item.label}
                        </DropdownMenuItem>
                    </React.Fragment>
                ))}
            </DropdownMenuContent>
        </DropdownMenu>
    );
};

export default RowMenu;
