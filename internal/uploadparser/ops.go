//go:build linux

package uploadparser

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"

	"gopds-api/internal/converter"
	"gopds-api/internal/epub2fb2"
	"gopds-api/internal/uploadgate"
	"gopds-api/internal/uploadproto"
	"gopds-api/models"
	"gopds-api/utils"
)

var jobKindlegen string

const (
	epubMaxEntries           = 2000
	epubMaxTotalUncompressed = 256 << 20
	epubMaxEntryUncompressed = 32 << 20
	epubMaxDocumentBytes     = 8 << 20
	epubMaxHTMLDepth         = 256
	fb2ZipMaxEntries         = 16
	maxRequestGenres         = 1000
	classDRM                 = "drm"
	classTooLarge            = "too_large"
)

type parserReport struct {
	uploadgate.GateReport
	Conversion *epub2fb2.Report `json:"epub_conversion,omitempty"`
}

func runProcess(ctx context.Context, h *uploadproto.RequestHeader, input []byte, out io.Writer) error {
	lim, genres, err := requestOptions(h)
	if err != nil {
		return err
	}
	opt := uploadgate.Options{Limits: lim, Genres: genres}
	var canonical *uploadgate.Canonical
	var conversion *epub2fb2.Report
	switch h.Kind {
	case uploadproto.KindEPUB:
		result, convertErr := epub2fb2.Convert(ctx, bytes.NewReader(input), int64(len(input)), epub2fb2.Options{Limits: epub2fb2.Limits{
			MaxEntries: epubMaxEntries, MaxTotalUncompressed: epubMaxTotalUncompressed,
			MaxEntryUncompressed: epubMaxEntryUncompressed, MaxDocumentBytes: epubMaxDocumentBytes,
			MaxHTMLDepth: epubMaxHTMLDepth, MaxOutputBytes: lim.MaxFB2Bytes,
		}})
		if convertErr != nil {
			return classError(convertErr)
		}
		conversion = &result.Report
		canonical, err = uploadgate.Canonicalize(ctx, result.FB2, opt)
		if err != nil {
			return classError(err)
		}
	case uploadproto.KindFB2Zip:
		zipLimits := uploadgate.ZipLimits{MaxEntries: fb2ZipMaxEntries, MaxFB2Bytes: lim.MaxFB2Bytes}
		fb2, zipErr := uploadgate.ReadFB2Zip(bytes.NewReader(input), int64(len(input)), zipLimits)
		if zipErr != nil {
			return classError(zipErr)
		}
		canonical, err = uploadgate.Canonicalize(ctx, fb2, opt)
		if err != nil {
			return classError(err)
		}
	case uploadproto.KindFB2:
		canonical, err = uploadgate.Canonicalize(ctx, input, opt)
		if err != nil {
			return classError(err)
		}
	default:
		return &JobError{Class: classBadRequest}
	}
	return writeBookReply(ctx, out, canonical, parserReport{GateReport: canonical.Report, Conversion: conversion}, lim)
}

func runSend(ctx context.Context, h *uploadproto.RequestHeader, input []byte, out io.Writer) error {
	lim, genres, err := requestOptions(h)
	if err != nil {
		return err
	}
	if len(h.Edits) == 0 {
		return &JobError{Class: classBadRequest}
	}
	var edits uploadgate.Metadata
	if decodeErr := decodeOneJSON(h.Edits, &edits); decodeErr != nil {
		return &JobError{Class: classBadRequest}
	}
	canonical, err := uploadgate.ApplyEdits(ctx, input, edits, uploadgate.Options{Limits: lim, Genres: genres})
	if err != nil {
		return classError(err)
	}
	return writeBookReply(ctx, out, canonical, parserReport{GateReport: canonical.Report}, lim)
}

func requestOptions(h *uploadproto.RequestHeader) (uploadgate.Limits, map[string]bool, error) {
	var lim uploadgate.Limits
	if len(h.Limits) > 0 {
		if err := decodeOneJSON(h.Limits, &lim); err != nil {
			return lim, nil, &JobError{Class: classBadRequest}
		}
	}
	lim = uploadgate.ClampLimits(lim)
	if len(h.Genres) > maxRequestGenres {
		return lim, nil, &JobError{Class: classBadRequest}
	}
	genres := make(map[string]bool, len(h.Genres))
	for _, genre := range h.Genres {
		if genre == "" || len(genre) > 64 {
			return lim, nil, &JobError{Class: classBadRequest}
		}
		genres[genre] = true
	}
	return lim, genres, nil
}

func decodeOneJSON(data []byte, target any) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(target); err != nil {
		return err
	}
	var extra any
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		return errors.New("data after JSON value")
	}
	return nil
}

//nolint:gocritic // Reply limits and report are immutable values.
func writeBookReply(ctx context.Context, out io.Writer, canonical *uploadgate.Canonical, report parserReport, lim uploadgate.Limits) error {
	meta, err := json.Marshal(canonical.Meta)
	if err != nil || len(meta) > 64<<10 {
		return &JobError{Class: classProcessingFailed}
	}
	epub, err := deriveEPUB(ctx, canonical.FB2, lim)
	if err != nil {
		return classError(err)
	}
	var mobi []byte
	if jobKindlegen != "" {
		workDir, workDirErr := os.Getwd()
		if workDirErr != nil {
			return workDirErr
		}
		mobi, err = utils.MobiFromEPUB(ctx, epub, workDir, jobKindlegen, lim.MaxMOBIBytes)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			codes, exitCode := "", -1
			var failure *utils.KindlegenError
			if errors.As(err, &failure) {
				codes, exitCode = failure.Codes, failure.ExitCode
			}
			if codes != "" {
				codes += " "
			}
			_, _ = fmt.Fprintf(os.Stderr, "%s%sexit=%d\n", kindlegenLogPrefix, codes, exitCode)
			report.Warnings = append(report.Warnings, "mobi_unavailable")
			mobi = nil
		}
	}
	reportJSON, err := json.Marshal(report)
	if err != nil || len(reportJSON) > lim.Meta.MaxReportBytes {
		return &JobError{Class: classProcessingFailed}
	}
	sections := []struct {
		tag  byte
		data []byte
	}{
		{uploadproto.SectionFB2, canonical.FB2}, {uploadproto.SectionMeta, meta},
		{uploadproto.SectionReport, reportJSON}, {uploadproto.SectionEPUB, epub},
	}
	if len(mobi) > 0 {
		sections = append(sections, struct {
			tag  byte
			data []byte
		}{uploadproto.SectionMOBI, mobi})
	}
	for _, section := range sections {
		if err := uploadproto.WriteSection(out, section.tag, section.data); err != nil {
			return err
		}
	}
	return nil
}

//nolint:gocritic // Limits are values in the phase interface.
func deriveEPUB(ctx context.Context, fb2 []byte, lim uploadgate.Limits) ([]byte, error) {
	parseLimits := converter.FB2ParseLimits{MaxNodes: lim.MaxNodes, MaxBinaries: lim.MaxBinaries}
	doc, meta, _, err := converter.ParseFB2CompleteLimited(ctx, fb2, true, parseLimits)
	if err != nil {
		return nil, err
	}
	rc, err := converter.NewEPUBGenerator().Following(ctx).GenerateEPUB(doc, meta)
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	data, err := io.ReadAll(io.LimitReader(rc, lim.MaxEPUBBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > lim.MaxEPUBBytes {
		return nil, fmt.Errorf("%w: EPUB", uploadgate.ErrTooLarge)
	}
	return stripGeneratedStylesheet(data, lim.MaxFB2Bytes)
}

func stripGeneratedStylesheet(data []byte, maxEntryBytes int64) ([]byte, error) {
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return nil, err
	}
	var out bytes.Buffer
	zw := zip.NewWriter(&out)
	for _, file := range zr.File {
		if file.Name == "OEBPS/style.css" {
			continue
		}
		rc, err := file.Open()
		if err != nil {
			return nil, err
		}
		payload, readErr := io.ReadAll(io.LimitReader(rc, maxEntryBytes+1))
		closeErr := rc.Close()
		if readErr != nil {
			return nil, readErr
		}
		if closeErr != nil {
			return nil, closeErr
		}
		if int64(len(payload)) > maxEntryBytes {
			return nil, uploadgate.ErrTooLarge
		}
		payload = bytes.ReplaceAll(payload, []byte("  <link rel=\"stylesheet\" type=\"text/css\" href=\"style.css\" />\n"), nil)
		payload = bytes.ReplaceAll(payload, []byte("<item id=\"style\" href=\"style.css\" media-type=\"text/css\"/>\n"), nil)
		header := file.FileHeader
		w, err := zw.CreateHeader(&header)
		if err != nil {
			return nil, err
		}
		if _, err := w.Write(payload); err != nil {
			return nil, err
		}
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

func classError(err error) error {
	class := classProcessingFailed
	switch {
	case errors.Is(err, epub2fb2.ErrDRM):
		class = classDRM
	case errors.Is(err, epub2fb2.ErrNotEPUB):
		class = "not_epub"
	case errors.Is(err, uploadgate.ErrNoText), errors.Is(err, epub2fb2.ErrNoText):
		class = "no_text"
	case errors.Is(err, uploadgate.ErrNoLanguage), errors.Is(err, epub2fb2.ErrNoLanguage):
		class = "no_language"
	case errors.Is(err, uploadgate.ErrNoGenre):
		class = string(models.UploadErrorGenreMissing)
	case errors.Is(err, uploadgate.ErrTooLarge), errors.Is(err, epub2fb2.ErrTooLarge),
		errors.Is(err, converter.ErrFB2NodeLimit), errors.Is(err, converter.ErrFB2BinaryLimit):
		class = classTooLarge
	case errors.Is(err, uploadgate.ErrBadArchive), errors.Is(err, epub2fb2.ErrUnsafePath):
		class = "bad_archive"
	case errors.Is(err, uploadgate.ErrNotFB2):
		class = "not_fb2"
	}
	return &JobError{Class: class}
}
