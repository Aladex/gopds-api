import React, { useEffect, useRef, useState } from 'react';
import { Link } from 'react-router';
import { useTranslation } from 'react-i18next';
import { toast } from 'sonner';
import { Upload } from 'lucide-react';

import ResponsiveSheet from '@/shared/components/ResponsiveSheet';
import { Button } from '@/shared/ui/button';
import { Progress } from '@/shared/ui/progress';
import { isApiError } from '@/api/errors';
import { getUpload, uploadFile, type OwnUpload } from '@/api/uploads';
import { linkUpload } from '@/api/requests';
import UploadDraftForm from '@/features/uploads/UploadDraftForm';
import { catalogBookPath, formatSize } from '@/features/uploads/uploadText';

/** How often a file being parsed is asked about. */
export const POLL_MS = 3000;

/** The statuses that are still on their way to a draft or a failure. */
const WORKING = new Set(['processing', 'sending']);

/** What the file picker offers: what the intake takes. */
const ACCEPT = '.epub,.fb2,.zip';

type Stage =
    | { kind: 'pick' }
    | { kind: 'sending'; percent: number }
    | { kind: 'processing'; id: string }
    | { kind: 'draft'; upload: OwnUpload }
    | { kind: 'exists'; bookId: number }
    | { kind: 'existsUpload' }
    | { kind: 'refused'; errorClass: string };

type UploadSheetProps = {
    open: boolean;
    onOpenChange: (open: boolean) => void;
    /** A draft to continue, from the list; otherwise the sheet starts at the picker. */
    resume?: OwnUpload | null;
    /** Something in the reader's uploads changed: the list asks again. */
    onChanged: () => void;
    /**
     * The request this file answers («У меня есть файл»): once the intake has
     * taken the file it is linked to the request, while it is still being
     * parsed and so long before it can be sent for review.
     */
    forRequest?: { id: string; title: string } | null;
};

/**
 * UploadSheet is how a book gets in (mockup s6), in the app's one
 * dialog-or-sheet: pick a file, watch it go, wait while the server parses
 * it, then correct what was recognized and send it to the moderators.
 *
 * The file goes up with its progress shown and can be cancelled. Then the
 * upload is asked about every three seconds until it is a draft or a
 * failure; closing the sheet stops the asking but not the parse, and the
 * upload waits in the list. A file the catalogue already has, or one the
 * reader sent before, is said as such, and a refusal names its reason.
 */
const UploadSheet: React.FC<UploadSheetProps> = ({
    open,
    onOpenChange,
    resume,
    onChanged,
    forRequest,
}) => {
    const { t, i18n } = useTranslation();
    // The page mounts the sheet afresh for each opening, so it starts at the
    // draft it was opened for, or at the picker.
    const [stage, setStage] = useState<Stage>(() =>
        resume ? { kind: 'draft', upload: resume } : { kind: 'pick' },
    );
    const [size, setSize] = useState<number | null>(null);
    const input = useRef<HTMLInputElement>(null);
    const sending = useRef<AbortController | null>(null);
    const language = i18n?.language ?? 'ru';

    // The upload is asked about while it is parsed, and no longer.
    const processingId = stage.kind === 'processing' ? stage.id : null;
    useEffect(() => {
        if (!processingId || !open) return;
        const controller = new AbortController();
        let timer: ReturnType<typeof setTimeout> | undefined;
        const settle = (upload: OwnUpload) => {
            onChanged();
            if (upload.status === 'draft') {
                setStage({ kind: 'draft', upload });
            } else if (upload.status === 'duplicate' && upload.catalog_book_id !== null) {
                setStage({ kind: 'exists', bookId: upload.catalog_book_id });
            } else {
                setStage({ kind: 'refused', errorClass: upload.error_class ?? 'default' });
            }
        };
        const poll = async () => {
            try {
                const upload = await getUpload(processingId, controller.signal);
                if (controller.signal.aborted) return;
                if (WORKING.has(upload.status)) {
                    timer = setTimeout(poll, POLL_MS);
                } else {
                    settle(upload);
                }
            } catch (error) {
                if (controller.signal.aborted) return;
                if (isApiError(error) && error.isNotFound) {
                    setStage({ kind: 'refused', errorClass: 'intake_lost' });
                    return;
                }
                // A lost answer is asked again, as the next tick would.
                timer = setTimeout(poll, POLL_MS);
            }
        };
        void poll();
        return () => {
            controller.abort();
            clearTimeout(timer);
        };
        // onChanged is the list's refresh; a new one need not restart the asking.
        // eslint-disable-next-line react-hooks/exhaustive-deps
    }, [processingId, open]);

    // A file on its way up goes no further once the sheet is gone: leaving
    // the page, a logout or another account signing in all take the sheet.
    useEffect(() => () => sending.current?.abort(), []);

    const start = async (file: File) => {
        const controller = new AbortController();
        sending.current = controller;
        setSize(file.size);
        setStage({ kind: 'sending', percent: 0 });
        try {
            const answer = await uploadFile(
                file,
                (sent, total) =>
                    setStage({
                        kind: 'sending',
                        percent: total > 0 ? Math.round((sent / total) * 100) : 0,
                    }),
                controller.signal,
            );
            if (answer.result === 'accepted') {
                onChanged();
                setStage({ kind: 'processing', id: answer.id });
                if (forRequest) {
                    linkUpload(forRequest.id, answer.id).then(
                        () => toast.success(t('requests.linked', { title: forRequest.title })),
                        () => toast.error(t('requests.linkFailed')),
                    );
                }
            } else if (answer.result === 'exists') {
                setStage({ kind: 'exists', bookId: answer.bookId });
            } else if (answer.result === 'exists_upload') {
                setStage({ kind: 'existsUpload' });
            } else {
                setStage({ kind: 'refused', errorClass: answer.errorClass });
            }
        } catch {
            // Only a cancel rejects: back to the picker.
            setStage({ kind: 'pick' });
        } finally {
            if (sending.current === controller) sending.current = null;
        }
    };

    const close = (next: boolean) => {
        if (!next) sending.current?.abort();
        onOpenChange(next);
    };

    const pickAnother = () => {
        setSize(null);
        setStage({ kind: 'pick' });
        input.current?.click();
    };

    const refusal = (errorClass: string) =>
        t(`uploads.refused.${errorClass}`, { defaultValue: t('uploads.refused.default') });

    const description = (() => {
        switch (stage.kind) {
            case 'draft':
                return (
                    <>
                        <span className="block font-medium break-all text-foreground">
                            {stage.upload.original_name}
                        </span>
                        {size !== null
                            ? t('uploads.sheet.recognized', { size: formatSize(size, language) })
                            : t('uploads.draftHint')}
                    </>
                );
            case 'processing':
                return t('uploads.sheet.processingHint');
            default:
                return forRequest ? (
                    <>
                        {t('uploads.sheet.pickHint')}{' '}
                        {t('requests.forRequest', { title: forRequest.title })}
                    </>
                ) : (
                    t('uploads.sheet.pickHint')
                );
        }
    })();

    const terminal =
        stage.kind === 'exists' || stage.kind === 'existsUpload' || stage.kind === 'refused';

    return (
        <ResponsiveSheet
            open={open}
            onOpenChange={close}
            title={t('uploads.sheet.title')}
            description={description}
            closeLabel={t('uploads.sheet.close')}
            dialogClassName="sm:max-w-lg"
            data-testid="upload-sheet"
            primary={
                terminal ? (
                    <Button onClick={pickAnother}>{t('uploads.sheet.another')}</Button>
                ) : undefined
            }
            secondary={
                stage.kind === 'draft' ? undefined : stage.kind === 'sending' ? (
                    <Button variant="outline" onClick={() => sending.current?.abort()}>
                        {t('uploads.sheet.cancel')}
                    </Button>
                ) : (
                    <Button variant="outline" onClick={() => close(false)}>
                        {t('uploads.sheet.close')}
                    </Button>
                )
            }
        >
            {/* Kept mounted through every stage, so «another file» can open it. */}
            <input
                ref={input}
                type="file"
                accept={ACCEPT}
                aria-label={t('uploads.sheet.pick')}
                tabIndex={-1}
                className="sr-only"
                onChange={(event) => {
                    const file = event.target.files?.[0];
                    event.target.value = '';
                    if (file) void start(file);
                }}
            />

            {stage.kind === 'pick' && (
                <Button className="self-start" onClick={() => input.current?.click()}>
                    <Upload aria-hidden="true" />
                    {t('uploads.sheet.pick')}
                </Button>
            )}

            {stage.kind === 'sending' && (
                <div className="flex flex-col gap-2" role="status">
                    <span className="text-sm">
                        {t('uploads.sheet.sending', { percent: stage.percent })}
                    </span>
                    <Progress
                        value={stage.percent}
                        aria-label={t('uploads.sheet.sending', { percent: stage.percent })}
                    />
                </div>
            )}

            {stage.kind === 'processing' && (
                <div className="flex flex-col gap-2" role="status">
                    <span className="text-sm">{t('uploads.sheet.processing')}</span>
                    <Progress aria-label={t('uploads.sheet.processing')} />
                </div>
            )}

            {stage.kind === 'exists' && (
                <p className="text-[15px]">
                    {t('uploads.sheet.exists')}{' '}
                    <Link to={catalogBookPath(stage.bookId)} onClick={() => close(false)}>
                        {t('uploads.sheet.existsLink')}
                    </Link>
                </p>
            )}

            {stage.kind === 'existsUpload' && (
                <p className="text-[15px]">{t('uploads.sheet.existsUpload')}</p>
            )}

            {stage.kind === 'refused' && (
                <p role="alert" className="text-[15px] text-destructive">
                    {refusal(stage.errorClass)}
                </p>
            )}

            {stage.kind === 'draft' && (
                <UploadDraftForm
                    key={stage.upload.id}
                    upload={stage.upload}
                    onCancel={() => close(false)}
                    onSent={() => {
                        toast.success(t('uploads.form.sent'));
                        onChanged();
                        close(false);
                    }}
                />
            )}
        </ResponsiveSheet>
    );
};

export default UploadSheet;
