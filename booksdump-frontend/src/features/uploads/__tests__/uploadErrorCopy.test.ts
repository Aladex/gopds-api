import ru from '@/locales/ru/translation.json';
import en from '@/locales/en/translation.json';

// models.UploadErrorClasses on the server, in its order: every class an
// upload can end with must read as a sentence, on both languages.
const SERVER_CLASSES = [
    'not_epub',
    'drm',
    'no_text',
    'no_language',
    'too_large',
    'bad_archive',
    'not_fb2',
    'unsafe_only',
    'processing_failed',
    'intake_lost',
    'expired',
    'genre_missing',
    'scan_failed',
    'account_deleted',
];

describe('upload failure copy', () => {
    it.each(SERVER_CLASSES)('has words for %s in Russian and English', (errorClass) => {
        const key = `uploads.refused.${errorClass}`;
        expect((ru as Record<string, string>)[key]).toBeTruthy();
        expect((en as Record<string, string>)[key]).toBeTruthy();
    });
});
