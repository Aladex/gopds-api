import React from 'react';
import { useTranslation } from 'react-i18next';
import { formatDistanceToNowStrict } from 'date-fns';
import { enGB, ru } from 'date-fns/locale';
import { Check, Clock } from 'lucide-react';

import { Badge } from '@/shared/ui/badge';
import { cn } from '@/shared/lib/utils';
import { bookPath } from '@/features/catalogue/addresses';
import type { UploadMeta, UploadPerson } from '@/api/uploads';

/** personName writes a person as the catalogue does: first, middle, last. */
export function personName(person: UploadPerson): string {
    const name = [person.first, person.middle, person.last]
        .map((part) => part?.trim())
        .filter(Boolean)
        .join(' ');
    return name || person.nickname?.trim() || '';
}

/** authorsLine is the authors of a book on one line, or an empty string. */
export function authorsLine(meta: UploadMeta | null | undefined): string {
    return (meta?.authors ?? []).map(personName).filter(Boolean).join(', ');
}

/** formatSize writes a file size in megabytes, as the mockups do: «1,2 МБ». */
export function formatSize(bytes: number, language: string): string {
    const megabytes = bytes / (1 << 20);
    const number = new Intl.NumberFormat(language, {
        maximumFractionDigits: megabytes < 10 ? 1 : 0,
    }).format(Math.max(megabytes, 0.1));
    return language.startsWith('ru') ? `${number} МБ` : `${number} MB`;
}

/** ago is how long since a moment, in the interface's language. */
export function ago(iso: string, language: string): string {
    const when = Date.parse(iso);
    if (Number.isNaN(when)) return '';
    // Seconds are counted by nobody: the last minute is «just now».
    if (Date.now() - when < 60_000) return language.startsWith('ru') ? 'только что' : 'just now';
    return formatDistanceToNowStrict(when, {
        addSuffix: true,
        locale: language.startsWith('ru') ? ru : enGB,
    });
}

type Tone = 'quiet' | 'done' | 'bad';

const TONE: Record<string, Tone> = {
    approved: 'done',
    rejected: 'bad',
    failed: 'bad',
    approval_failed: 'bad',
};

/**
 * StatusChip is an upload's status as the mockups draw it: a quiet chip for
 * the steps on the way, the primary colour for «in the library» (the one
 * outcome the reader waits for) and the destructive tint for a refusal. The
 * colour always comes with the word.
 */
export const StatusChip: React.FC<{ status: string; labelKey: string }> = ({
    status,
    labelKey,
}) => {
    const { t } = useTranslation();
    const tone = TONE[status] ?? 'quiet';
    return (
        <Badge
            variant={tone === 'done' ? 'default' : 'secondary'}
            className={cn(
                'h-6 gap-1.5 px-2.5 text-[13px] font-normal',
                tone === 'bad' && 'bg-destructive/10 text-destructive',
            )}
        >
            {status === 'pending' && <Clock aria-hidden="true" />}
            {status === 'approved' && <Check aria-hidden="true" />}
            {t(`${labelKey}.${status}`)}
        </Badge>
    );
};

/**
 * catalogBookPath is how uploads and moderation name the page of one
 * catalogue book: the book's own page, the same address every card's title
 * links to. Kept under the name its callers were written with.
 */
export const catalogBookPath = bookPath;
