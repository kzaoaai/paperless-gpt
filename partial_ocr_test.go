package main

import (
	"context"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// twoPageScan builds a two-page scan: an image on each page, text only as an
// invisible OCR layer.
func twoPageScan() []byte {
	page := "<< /Type /Page /Parent 2 0 R /MediaBox [0 0 300 200] /Contents 5 0 R /Resources << /Font << /F1 6 0 R >> /XObject << /Im1 7 0 R >> >> >>"
	content := "q 300 0 0 200 0 0 cm /Im1 Do Q\nBT 3 Tr /F1 12 Tf 20 100 Td (Invoice) Tj ET\n"
	return pdfOf(
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Kids [3 0 R 4 0 R] /Count 2 >>",
		page,
		page,
		fmt.Sprintf("<< /Length %d >>\nstream\n%sendstream", len(content), content),
		"<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica >>",
		"<< /Type /XObject /Subtype /Image /Width 1 /Height 1 /ColorSpace /DeviceGray /BitsPerComponent 8 /Length 1 >>\nstream\n\xffendstream",
	)
}

func runTwoPageOCR(t *testing.T, limit int) (*ProcessedDocument, bool) {
	t.Helper()
	env := newTestEnv(t)
	t.Cleanup(env.teardown)
	require.NoError(t, env.db.AutoMigrate(&OCRPageResult{}))
	shortenTaskPolling(t)

	const documentID = 3101
	original := twoPageScan()
	env.setMockResponse(fmt.Sprintf("/api/documents/%d/download/", documentID), func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.Write(original)
	})
	env.client.CacheFolder = t.TempDir()

	uploaded := false
	env.setMockResponse(fmt.Sprintf("/api/documents/%d/update_version/", documentID), func(w http.ResponseWriter, _ *http.Request) {
		uploaded = true
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(`"task-partial"`))
	})
	env.setMockResponse("/api/tasks/", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(`{"count":1,"results":[{"task_id":"task-partial","status":"success"}]}`))
	})

	app := &App{Client: env.client, Database: env.db, ocrProvider: &hocrStubProvider{word: "Invoice"}, ocrProcessMode: "pdf"}
	options := OCROptions{UploadPDF: true, UploadMode: PDFUploadModeVersion, ProcessMode: "pdf", PromptOverride: "OCR", LimitPages: limit}
	doc, err := app.ProcessDocumentOCR(context.Background(), documentID, options, "")
	require.NoError(t, err)
	return doc, uploaded
}

// A document longer than OCR_LIMIT_PAGES is recognized only up to the limit:
// the run must say its text is partial, so the loop does not write it over the
// document's own text of every page (docs 2034 and 2295 lost pages 31+ that way).
func TestProcessDocumentOCRMarksAPageLimitedRunPartial(t *testing.T) {
	doc, uploaded := runTwoPageOCR(t, 1)

	assert.True(t, doc.PartialText, "1 of 2 pages recognized")
	assert.Equal(t, "skipped", doc.PDFAction)
	assert.Contains(t, doc.PDFDetail, "Only 1 of 2 pages")
	assert.False(t, uploaded, "no searchable PDF for a partial run")
}

func TestProcessDocumentOCRWithoutALimitIsNotPartial(t *testing.T) {
	doc, _ := runTwoPageOCR(t, 0)

	assert.False(t, doc.PartialText, "every page recognized")
	assert.NotEqual(t, "skipped", doc.PDFAction, doc.PDFDetail)
}

func TestOCRContentKeepsTheDocumentsOwnTextAfterAPartialRun(t *testing.T) {
	partial := &ProcessedDocument{Text: "pages 1-30", PartialText: true}
	whole := &ProcessedDocument{Text: "every page"}

	assert.Equal(t, "", ocrContent(partial, "paperless-ngx's text of all 34 pages", nil),
		"a partial run leaves the document's own text alone")
	assert.Equal(t, "pages 1-30", ocrContent(partial, "  \n", nil),
		"a document with no text of its own gets the partial text, which is better than nothing")
	assert.Equal(t, "every page", ocrContent(whole, "old text", nil),
		"a complete run writes its text as before")
}

func TestCreatedDateInFuture(t *testing.T) {
	now := time.Date(2026, 12, 15, 22, 0, 0, 0, time.FixedZone("PST", -8*3600))
	day := func(s string) time.Time { d, _ := time.Parse("2006-01-02", s); return d }

	assert.False(t, createdDateInFuture(day("2026-12-15"), now), "today")
	assert.False(t, createdDateInFuture(day("2026-12-16"), now), "tomorrow: a time-zone difference")
	assert.True(t, createdDateInFuture(day("2026-12-17"), now))
	assert.True(t, createdDateInFuture(day("2026-12-31"), now), "doc 2288's Dec 31 of the coming plan year")
	assert.False(t, createdDateInFuture(day("2024-12-31"), now))
}
