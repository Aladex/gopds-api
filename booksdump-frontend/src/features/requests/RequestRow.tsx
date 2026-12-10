import React, { useState } from 'react';
import { useTranslation } from 'react-i18next';
import { toast } from 'sonner';
import { BookOpen, Check, Upload, Users } from 'lucide-react';

import ResponsiveSheet from '@/shared/components/ResponsiveSheet';
import { Button } from '@/shared/ui/button';
import { Field } from '@/shared/ui/field';
import { Textarea } from '@/shared/ui/textarea';
import { isApiError } from '@/api/errors';
import { complain, getRequest, unvote, vote, type PublicRequest } from '@/api/requests';
import BookPreviewDialog from '@/features/catalogue/BookPreviewDialog';
import UploadSheet from '@/features/uploads/UploadSheet';
import RowMenu, { type RowMenuItem } from '@/features/requests/RowMenu';
import RequestStatusChip from '@/features/requests/RequestStatusChip';
import { authorOrNone, sourceLine, waitLine } from '@/features/requests/requestText';

/** The longest complaint note the server takes. */
const NOTE_LIMIT = 300;

type RequestRowProps = {
    request: PublicRequest;
    /** Uploads are open to this reader: «У меня есть файл». */
    canUpload: boolean;
    /** The request as the server answered after a vote. */
    onChange: (next: PublicRequest) => void;
    /** The request is no longer this reader's to see. */
    onGone?: (id: string) => void;
    /** A moderator's own items, below the reader's in the «···» menu. */
    moderatorItems?: RowMenuItem[];
    /** The heading level of the title: h3 on the page, h4 inside a card. */
    headingLevel?: 'h3' | 'h4';
};

/**
 * VoteButton is «Я тоже жду» and, once pressed, «Вы ждёте», which takes the
 * vote back. The count shown is always the server's: the vote's answer
 * carries the request, and after taking it back the request is asked again.
 */
export const VoteButton: React.FC<{
    request: PublicRequest;
    onChange: (next: PublicRequest) => void;
    onGone?: (id: string) => void;
}> = ({ request, onChange, onGone }) => {
    const { t } = useTranslation();
    const [busy, setBusy] = useState(false);

    const toggle = async () => {
        setBusy(true);
        try {
            if (request.you_wait) {
                await unvote(request.id);
                try {
                    onChange(await getRequest(request.id));
                } catch (error) {
                    if (isApiError(error) && error.isNotFound) onGone?.(request.id);
                }
            } else {
                const answer = await vote(request.id);
                onChange({ ...request, ...answer.request });
            }
        } catch {
            toast.error(t('requests.voteFailed'));
        } finally {
            setBusy(false);
        }
    };

    return request.you_wait ? (
        <Button size="sm" disabled={busy} aria-pressed onClick={() => void toggle()}>
            <Check aria-hidden="true" />
            {t('requests.voted')}
        </Button>
    ) : (
        <Button
            size="sm"
            variant="outline"
            disabled={busy}
            aria-pressed={false}
            onClick={() => void toggle()}
        >
            {t('requests.vote')}
        </Button>
    );
};

/** FileButton is «У меня есть файл»: the upload sheet, tied to the request. */
export const FileButton: React.FC<{ request: PublicRequest }> = ({ request }) => {
    const { t } = useTranslation();
    const [open, setOpen] = useState(false);
    // A new sheet per opening: it starts at the picker each time.
    const [opening, setOpening] = useState(0);
    return (
        <>
            <Button
                size="sm"
                variant="outline"
                onClick={() => {
                    setOpening((n) => n + 1);
                    setOpen(true);
                }}
            >
                <Upload aria-hidden="true" />
                {t('requests.haveFile')}
            </Button>
            {opening > 0 && (
                <UploadSheet
                    key={opening}
                    open={open}
                    onOpenChange={setOpen}
                    onChanged={() => {}}
                    forRequest={{ id: request.id, title: request.title }}
                />
            )}
        </>
    );
};

/** ComplaintSheet is «Пожаловаться»: an optional note for the moderators. */
const ComplaintSheet: React.FC<{
    request: PublicRequest;
    open: boolean;
    onOpenChange: (open: boolean) => void;
}> = ({ request, open, onOpenChange }) => {
    const { t } = useTranslation();
    const [note, setNote] = useState('');
    const [busy, setBusy] = useState(false);
    const id = `complaint-${request.id}`;

    const send = async () => {
        setBusy(true);
        try {
            await complain(request.id, note.trim());
            toast.success(t('requests.complained'));
            setNote('');
            onOpenChange(false);
        } catch {
            toast.error(t('requests.complainFailed'));
        } finally {
            setBusy(false);
        }
    };

    return (
        <ResponsiveSheet
            open={open}
            onOpenChange={onOpenChange}
            title={t('requests.complain')}
            description={t('requests.complainText', { title: request.title })}
            closeLabel={t('requests.close')}
            dialogClassName="sm:max-w-md"
            primary={
                <Button disabled={busy} onClick={() => void send()}>
                    {t('requests.complainSend')}
                </Button>
            }
            secondary={
                <Button variant="outline" onClick={() => onOpenChange(false)}>
                    {t('requests.cancel')}
                </Button>
            }
        >
            <Field id={id} label={t('requests.complainNote')}>
                <Textarea
                    id={id}
                    value={note}
                    maxLength={NOTE_LIMIT}
                    onChange={(event) => setNote(event.target.value)}
                />
            </Field>
        </ResponsiveSheet>
    );
};

/**
 * RequestRow is one request of the public list (mockups s11, s12): the title
 * and author as the reader wrote them, rendered as text, how many wait, and
 * what the reader can do. An appeared request says where its book came from
 * and opens it.
 */
const RequestRow: React.FC<RequestRowProps> = ({
    request,
    canUpload,
    onChange,
    onGone,
    moderatorItems = [],
    headingLevel = 'h3',
}) => {
    const { t } = useTranslation();
    const [complaining, setComplaining] = useState(false);
    const [reading, setReading] = useState(false);
    const Heading = headingLevel;
    const author = request.author.trim();
    const appeared = request.status === 'appeared';

    const items: RowMenuItem[] = [
        ...(appeared
            ? []
            : [
                  {
                      key: 'complain',
                      label: t('requests.complain'),
                      onSelect: () => setComplaining(true),
                  },
              ]),
        ...moderatorItems.map((item, index) => ({
            ...item,
            separated: index === 0 && !appeared,
        })),
    ];

    return (
        <li className="flex flex-col gap-2 rounded-lg border border-border bg-card p-3.5">
            <div className="flex items-start justify-between gap-2">
                <div className="min-w-0">
                    <Heading className="m-0 text-base leading-[21px] font-semibold break-words">
                        {request.title}
                    </Heading>
                    <div
                        className={
                            author
                                ? 'mt-0.5 text-sm break-words'
                                : 'mt-0.5 text-sm text-muted-foreground'
                        }
                    >
                        {authorOrNone(t, request.author)}
                    </div>
                </div>
                {items.length > 0 && (
                    <RowMenu items={items} subject={request.title} className="-mt-1.5 -mr-1.5" />
                )}
            </div>

            {appeared ? (
                <>
                    <span className="text-sm text-muted-foreground">
                        {t('requests.appearedLine', {
                            source: sourceLine(t, request),
                            count: request.voters_at_close ?? request.voters,
                        })}
                    </span>
                    {request.book_id !== undefined && (
                        <Button size="sm" className="self-start" onClick={() => setReading(true)}>
                            <BookOpen aria-hidden="true" />
                            {t('requests.read')}
                        </Button>
                    )}
                </>
            ) : (
                <>
                    <div className="flex flex-wrap items-center gap-2 text-sm">
                        <span className="flex items-center gap-1.5">
                            <Users aria-hidden="true" className="size-4" />
                            {waitLine(t, request)}
                        </span>
                        {request.status !== 'waiting' && (
                            <RequestStatusChip status={request.status} />
                        )}
                    </div>
                    <div className="mt-0.5 flex flex-wrap items-center gap-2">
                        <VoteButton request={request} onChange={onChange} onGone={onGone} />
                        {canUpload && <FileButton request={request} />}
                    </div>
                </>
            )}

            <ComplaintSheet request={request} open={complaining} onOpenChange={setComplaining} />
            {appeared && (
                <BookPreviewDialog
                    open={reading}
                    bookId={reading ? (request.book_id ?? null) : null}
                    onClose={() => setReading(false)}
                />
            )}
        </li>
    );
};

export default RequestRow;
