package main

// Proof of need (docs/evidence.md). An applicant can attach a few documents to their case; the reviewers who decide the case can open them. What a
// document proves is for a person to judge: this code makes sure it is what it says it is (a PDF or an image, not a program), keeps it sealed, shows
// it only to the staff who review cases, and records every time one is opened.
//
//	EVIDENCE_REQUIRED_TO_APPROVE=1   a reviewer cannot approve a held case until the applicant has attached at least one document

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"strings"
	"time"
	"unicode"

	"github.com/jackc/pgx/v5"

	"glassbox/lib"
)

const (
	evidenceMaxFiles = 5
	evidenceMaxBytes = 5 << 20
	evidenceMaxTotal = 15 << 20
	evidenceBody     = 8 << 20 // a 5 MiB file is about 6.7 MiB as base64, plus the JSON around it
)

// sniffEvidence names the type of a file from what it starts with, not from what the uploader says it is.
func sniffEvidence(b []byte) string {
	switch {
	case bytes.HasPrefix(b, []byte("%PDF-")):
		return "application/pdf"
	case bytes.HasPrefix(b, []byte("\x89PNG\r\n\x1a\n")):
		return "image/png"
	case len(b) > 3 && b[0] == 0xff && b[1] == 0xd8 && b[2] == 0xff:
		return "image/jpeg"
	}
	return ""
}

// cleanFileName keeps the last path element, drops control characters and shortens it. It is only a label.
func cleanFileName(s string) string {
	if i := strings.LastIndexAny(s, `/\`); i >= 0 {
		s = s[i+1:]
	}
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, s)
	if r := []rune(strings.TrimSpace(s)); len(r) > 100 {
		s = string(r[:100])
	}
	if s = strings.TrimSpace(s); s == "" {
		return "document"
	}
	return s
}

func evidenceRequired() bool { return lib.EnvOr("EVIDENCE_REQUIRED_TO_APPROVE", "") == "1" }

func (a *App) evidenceItems(r *http.Request, tx pgx.Tx, appID string) ([]map[string]any, error) {
	rows, err := tx.Query(r.Context(), `SELECT id, name, content_type, size_bytes, created_at FROM case_evidence WHERE application_id=$1 ORDER BY created_at, id`, appID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []map[string]any{}
	for rows.Next() {
		var id, name, ct string
		var size int
		var at time.Time
		if err := rows.Scan(&id, &name, &ct, &size, &at); err != nil {
			return nil, err
		}
		out = append(out, map[string]any{"id": id, "name": name, "content_type": ct, "size": size, "added_at": at.UTC().Format(time.RFC3339)})
	}
	return out, rows.Err()
}

// evidenceList is GET /v1/applications/{id}/evidence: the applicant sees what they attached (names and sizes, never the contents again).
func (a *App) evidenceList(w http.ResponseWriter, r *http.Request) error {
	var out []map[string]any
	err := a.tx(r.Context(), func(tx pgx.Tx) error {
		if err := a.applicantOwns(r, tx, r.PathValue("id")); err != nil {
			return err
		}
		var err error
		out, err = a.evidenceItems(r, tx, r.PathValue("id"))
		return err
	})
	if err != nil {
		return err
	}
	lib.WriteJSON(w, http.StatusOK, map[string]any{"items": out, "max_files": evidenceMaxFiles, "max_bytes": evidenceMaxBytes})
	return nil
}

// evidenceAdd is POST /v1/applications/{id}/evidence {"name": "lease.pdf", "data": "<base64>"}.
func (a *App) evidenceAdd(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		Name string `json:"name"`
		Data string `json:"data"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, evidenceBody)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			return fail(http.StatusRequestEntityTooLarge, "a document can be at most %d MB", evidenceMaxBytes>>20)
		}
		return fail(http.StatusBadRequest, "invalid JSON body")
	}
	data, err := base64.StdEncoding.DecodeString(in.Data)
	if err != nil || len(data) == 0 {
		return fail(http.StatusBadRequest, "data must be the file, base64 encoded")
	}
	if len(data) > evidenceMaxBytes {
		return fail(http.StatusRequestEntityTooLarge, "a document can be at most %d MB", evidenceMaxBytes>>20)
	}
	ct := sniffEvidence(data)
	if ct == "" {
		return fail(http.StatusUnsupportedMediaType, "attach a PDF, PNG or JPEG file")
	}
	appID := r.PathValue("id")
	id := newToken("evd_")
	sum := sha256.Sum256(data)
	var item map[string]any
	var putKey string // an object already written, to be removed again if the row cannot be
	err = a.tx(r.Context(), func(tx pgx.Tx) error {
		putKey = ""
		if err := a.applicantOwns(r, tx, appID); err != nil {
			return err
		}
		var n, total int
		if err := tx.QueryRow(r.Context(), `SELECT count(*), COALESCE(sum(size_bytes),0) FROM case_evidence WHERE application_id=$1`, appID).Scan(&n, &total); err != nil {
			return err
		}
		if n >= evidenceMaxFiles || total+len(data) > evidenceMaxTotal {
			return fail(http.StatusConflict, "a case can have at most %d documents (%d MB in all): remove one first", evidenceMaxFiles, evidenceMaxTotal>>20)
		}
		name := cleanFileName(in.Name)
		sealed := a.vault.Seal(data, "evidence:"+id+":"+appID)
		storage, key, inline := "db", "", sealed
		if a.evidence != nil {
			storage, key, inline = "s3", a.evidencePrefix+a.charityID+"/"+id, nil
			if err := a.evidence.Put(r.Context(), key, sealed); err != nil {
				log.Printf("evidence: could not store %s: %v", id, err)
				return fail(http.StatusBadGateway, "the document could not be stored: try again in a moment")
			}
			putKey = key
		}
		if _, err := tx.Exec(r.Context(), `INSERT INTO case_evidence (id, charity_id, application_id, name, content_type, size_bytes, sha256, data_enc, storage, storage_key) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,NULLIF($10,''))`,
			id, a.charityID, appID, name, ct, len(data), hex.EncodeToString(sum[:]), inline, storage, key); err != nil {
			return err
		}
		item = map[string]any{"id": id, "name": name, "content_type": ct, "size": len(data)}
		// Told once per case, and only when a person is waiting on it.
		var waiting int
		if err := tx.QueryRow(r.Context(), `SELECT count(*) FROM decisions WHERE application_id=$1 AND needs_human AND reviewed_by IS NULL`, appID).Scan(&waiting); err != nil {
			return err
		}
		if waiting > 0 {
			return a.notifyStaff(r.Context(), tx, rolesReview, "evidence_added", nil, appID)
		}
		return nil
	})
	if err != nil {
		if putKey != "" {
			a.dropObject(putKey)
		}
		return err
	}
	lib.WriteJSON(w, http.StatusCreated, item)
	return nil
}

// evidenceRemove is POST /v1/applications/{id}/evidence/{eid}/remove: the applicant can take a document back until a payment has been made.
func (a *App) evidenceRemove(w http.ResponseWriter, r *http.Request) error {
	appID := r.PathValue("id")
	var objKey string
	err := a.tx(r.Context(), func(tx pgx.Tx) error {
		if err := a.applicantOwns(r, tx, appID); err != nil {
			return err
		}
		var paid int
		if err := tx.QueryRow(r.Context(), `SELECT count(*) FROM payouts p JOIN decisions d ON d.id=p.decision_id WHERE d.application_id=$1`, appID).Scan(&paid); err != nil {
			return err
		}
		if paid > 0 {
			return fail(http.StatusConflict, "documents stay on a case once a payment has been made for it")
		}
		var key *string
		if err := tx.QueryRow(r.Context(), `DELETE FROM case_evidence WHERE id=$1 AND application_id=$2 RETURNING storage_key`, r.PathValue("eid"), appID).Scan(&key); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return fail(http.StatusNotFound, "no such document")
			}
			return err
		}
		if key != nil {
			objKey = *key
		}
		return nil
	})
	if err != nil {
		return err
	}
	if objKey != "" {
		a.dropObject(objKey)
	}
	lib.WriteJSON(w, http.StatusOK, map[string]string{"status": "removed"})
	return nil
}

// staffEvidenceList is GET /v1/cases/{id}/evidence for the reviewers of a case.
func (a *App) staffEvidenceList(w http.ResponseWriter, r *http.Request, _ Staff) error {
	var out []map[string]any
	err := a.tx(r.Context(), func(tx pgx.Tx) error {
		var err error
		out, err = a.evidenceItems(r, tx, r.PathValue("id"))
		return err
	})
	if err != nil {
		return err
	}
	lib.WriteJSON(w, http.StatusOK, map[string]any{"items": out})
	return nil
}

// staffEvidenceGet is GET /v1/cases/{id}/evidence/{eid}: the file, base64 encoded, with its fingerprint. Each time is written to the staff audit log.
func (a *App) staffEvidenceGet(w http.ResponseWriter, r *http.Request, s Staff) error {
	appID, id := r.PathValue("id"), r.PathValue("eid")
	var out map[string]any
	err := a.tx(r.Context(), func(tx pgx.Tx) error {
		var name, ct, sum string
		var enc []byte
		var key *string
		if err := tx.QueryRow(r.Context(), `SELECT name, content_type, sha256, data_enc, storage_key FROM case_evidence WHERE id=$1 AND application_id=$2`, id, appID).Scan(&name, &ct, &sum, &enc, &key); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return fail(http.StatusNotFound, "no such document")
			}
			return err
		}
		if key != nil {
			if a.evidence == nil {
				return fail(http.StatusServiceUnavailable, "this document is in object storage, which is not configured on this server")
			}
			var err error
			if enc, err = a.evidence.Get(r.Context(), *key); err != nil {
				log.Printf("evidence: could not read %s: %v", id, err)
				return fail(http.StatusBadGateway, "the document could not be read: try again in a moment")
			}
		}
		data, err := a.vault.Open(enc, "evidence:"+id+":"+appID)
		if err != nil {
			return err
		}
		if err := a.audit(r.Context(), tx, "evidence_viewed", "", s.ID, "", appID+" "+id); err != nil {
			return err
		}
		out = map[string]any{"id": id, "name": name, "content_type": ct, "sha256": sum, "data": base64.StdEncoding.EncodeToString(data)}
		return nil
	})
	if err != nil {
		return err
	}
	lib.WriteJSON(w, http.StatusOK, out)
	return nil
}

// dropObject removes an object that no row points at any more. A failure leaves a sealed, unreferenced object: it is logged, not retried.
func (a *App) dropObject(key string) {
	if a.evidence == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err := a.evidence.Delete(ctx, key); err != nil {
		log.Printf("evidence: could not delete the object %s: %v", key, err)
	}
}
