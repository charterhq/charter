package api

import (
	"bytes"
	"errors"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/charterhq/charter/internal/files"
	"github.com/charterhq/charter/internal/run"
)

// uploadFile: POST /v1/objects/{id}/conversations/{cid}/files?name=&pasted=1 with the file as the body → 201
// {id, name, kind, media_type, size, pasted}. pasted=1: a long text pasted into the message. One file a request: the client shows progress and retries per file.
// The file is a draft of the caller until a message carries it.
func (s *Server) uploadFile(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	if !s.mayTalkOn(w, r, id) {
		return
	}
	if r.ContentLength < 0 {
		writeErr(w, http.StatusLengthRequired, "Content-Length is required")
		return
	}
	if r.ContentLength > files.MaxFile {
		writeTooLarge(w, files.MaxFile)
		return
	}
	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, files.MaxFile))
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			writeTooLarge(w, files.MaxFile)
			return
		}
		writeErr(w, http.StatusBadRequest, "reading the body: "+err.Error())
		return
	}
	v, err := s.Engine.UploadFile(r.Context(), run.Upload{ObjectID: id, ConversationID: chi.URLParam(r, "cid"),
		By: caller(r.Context()), Name: r.URL.Query().Get("name"), Data: data, Pasted: r.URL.Query().Get("pasted") == "1"})
	var tooLarge *run.TooLargeError
	switch {
	case err == nil:
		writeJSON(w, http.StatusCreated, v)
	case errors.As(err, &tooLarge):
		writeTooLarge(w, tooLarge.Limit)
	case errors.Is(err, files.ErrUnsupported):
		writeJSON(w, http.StatusUnsupportedMediaType, map[string]any{"error": err.Error(), "code": "unsupported_type", "allowed": files.Allowed})
	case errors.Is(err, files.ErrUnreadable):
		writeErrCode(w, http.StatusUnprocessableEntity, "unreadable", err.Error())
	case errors.Is(err, run.ErrQuota):
		writeJSON(w, http.StatusTooManyRequests, map[string]any{"error": err.Error(), "code": "quota",
			"drafts": files.DraftsPerUser, "object_bytes": files.BytesPerObject})
	default:
		s.objectErr(w, err)
	}
}

func writeTooLarge(w http.ResponseWriter, limit int64) {
	writeJSON(w, http.StatusRequestEntityTooLarge, map[string]any{"error": "the file is too large", "code": "too_large", "limit": limit})
}

// getFile: GET /v1/objects/{id}/files/{fid} → the bytes. A draft is the uploader's only. What people
// upload is served so that a browser never runs it: the type is one the core chose, text is plain,
// the sandbox CSP and nosniff hold, and anything but an image is a download.
func (s *Server) getFile(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	f, err := s.Engine.File(r.Context(), id, chi.URLParam(r, "fid"), caller(r.Context()))
	if errors.Is(err, run.ErrFileNotFound) {
		writeNotFound(w)
		return
	}
	if err != nil {
		s.objectErr(w, err)
		return
	}
	h := w.Header()
	ct, disposition := f.MediaType, "attachment"
	switch f.Kind {
	case files.Image:
		disposition = "inline"
	case files.Text:
		ct = "text/plain; charset=utf-8"
	}
	h.Set("Content-Type", ct)
	h.Set("Content-Disposition", contentDisposition(disposition, f.Name))
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Content-Security-Policy", "default-src 'none'; sandbox")
	h.Set("Cross-Origin-Resource-Policy", "same-origin")
	h.Set("Cache-Control", "private, no-cache")
	h.Set("ETag", `"`+f.SHA256+`"`)
	http.ServeContent(w, r, "", f.Created, bytes.NewReader(f.Data))
}

// contentDisposition names the file for the browser; a name mime cannot encode falls back to "file".
func contentDisposition(kind, name string) string {
	if v := mime.FormatMediaType(kind, map[string]string{"filename": name}); v != "" {
		return v
	}
	return kind + `; filename="file"`
}

// deleteFile: DELETE /v1/objects/{id}/files/{fid} → 204. Only a draft, only by its uploader.
func (s *Server) deleteFile(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	err := s.Engine.DeleteDraft(r.Context(), id, chi.URLParam(r, "fid"), caller(r.Context()))
	switch {
	case err == nil:
		w.WriteHeader(http.StatusNoContent)
	case errors.Is(err, run.ErrFileNotFound):
		writeNotFound(w)
	case errors.Is(err, run.ErrFileSent):
		writeErrCode(w, http.StatusConflict, "sent", err.Error())
	default:
		s.objectErr(w, err)
	}
}

// messageParts checks the parts a person sends with a message: files by id, http(s) links, one answer of
// the published agent by its talk and run.
func messageParts(parts []sentPart) (run.Attachments, []string) {
	var a run.Attachments
	var problems []string
	for i, p := range parts {
		switch p.Type {
		case "file":
			if p.ID == "" {
				problems = append(problems, "parts["+strconv.Itoa(i)+"]: a file needs an id")
				continue
			}
			a.Files = append(a.Files, p.ID)
		case "link":
			u, err := url.Parse(p.URL)
			if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || len(p.URL) > 2048 {
				problems = append(problems, "parts["+strconv.Itoa(i)+"]: a link must be an http or https address")
				continue
			}
			a.Links = append(a.Links, p.URL)
		case "quote":
			if a.Quote != nil || p.Conversation == "" || p.RunID == "" {
				problems = append(problems, "parts["+strconv.Itoa(i)+"]: a message carries one quote, with its conversation and run_id")
				continue
			}
			a.Quote = &run.QuoteRef{Conversation: p.Conversation, Run: p.RunID, Omit: p.Omit}
		default:
			problems = append(problems, "parts["+strconv.Itoa(i)+"]: unknown type "+strings.TrimSpace(p.Type))
		}
	}
	if len(a.Files) > files.PerMessage {
		problems = append(problems, "a message carries at most "+strconv.Itoa(files.PerMessage)+" files")
	}
	return a, problems
}

type sentPart struct {
	Type string `json:"type"`
	ID   string `json:"id"`
	URL  string `json:"url"`
	// a quote: the talk and the run of the answer, and what of it stays out
	Conversation string   `json:"conversation"`
	RunID        string   `json:"run_id"`
	Omit         []string `json:"omit"`
}
