package main

import (
	"crypto/subtle"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"

	"glassbox/lib"
	"glassbox/lib/events"
	"glassbox/lib/secrets"
)

type Server struct {
	log      *Log
	mu       sync.RWMutex
	allowed  signerSet       // signer DID -> the record types it may append
	fixed    map[string]bool // DIDs bound by configuration: runtime registration can not widen them
	dev      bool            // GLASSBOX_DEV_KEYS=1: the "*" (any type) binding is accepted
	appendTk string
	// attestedTk is the credential only the API holds. An aws-nitro inference.receipt is appended
	// only with it, because only the API can check the attestation document (the log never sees it).
	// Empty means such receipts are refused outright.
	attestedTk string
	// appendSrc, when set, supplies the append token and lets it rotate (Secrets Manager); appendTk
	// is then only the value at start.
	appendSrc *secrets.Source
	signers   string // file persisting signers registered at runtime ("" = memory only)
	// Optional NATS notifications (NATS_ENABLED=1); nil or disabled otherwise. A notification says that a
	// record exists; nothing reads it back to decide anything.
	events *events.Client
}

// permits reports whether the signer is bound to the record type.
func (s *Server) permits(did, typ string) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.allowed.permits(did, typ)
}

func (s *Server) known(did string) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	_, ok := s.allowed[did]
	return ok
}

// handleSigners lets the API register staff DIDs, so a named human can sign rule.publish records. The
// request must name the record types the signer may append; none is refused, and only the types in
// registrableTypes (rule.publish) can be granted at runtime. "*" is dev-only.
func (s *Server) handleSigners(w http.ResponseWriter, r *http.Request) {
	var in struct {
		DID   string   `json:"did"`
		Types []string `json:"types"`
	}
	if !lib.ReadJSON(w, r, &in) {
		return
	}
	if err := lib.ValidSignerDID(in.DID); err != nil {
		lib.WriteError(w, http.StatusBadRequest, err.Error())
		return
	}
	types, err := parseTypes(in.Types, s.dev)
	if err != nil {
		code := http.StatusBadRequest
		if errors.Is(err, errDevOnly) {
			code = http.StatusForbidden
		}
		log.Printf("log: refused to register signer %s: %v", in.DID, err)
		lib.WriteError(w, code, err.Error())
		return
	}
	if len(types) == 0 {
		log.Printf("log: refused to register signer %s: no record types", in.DID)
		lib.WriteError(w, http.StatusBadRequest, "types is required: name the record types this signer may append")
		return
	}
	for t := range types {
		if t != lib.AnyRecordType && !registrableTypes[t] && !s.dev {
			log.Printf("log: refused to register signer %s for %s: not registrable at runtime", in.DID, t)
			lib.WriteError(w, http.StatusForbidden, "record type "+t+" can not be granted by registration; bind it in LOG_ALLOWED_SIGNERS")
			return
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.allowed == nil {
		s.allowed = signerSet{}
	}
	switch {
	case s.allowed.covers(in.DID, types):
		// Already bound to at least these types: nothing to change.
	case s.fixed[in.DID]:
		log.Printf("log: refused to widen configured signer %s", in.DID)
		lib.WriteError(w, http.StatusConflict, "this signer is bound by configuration to: "+typeList(s.allowed[in.DID])+"; registration can not widen it")
		return
	default:
		if s.signers != "" {
			f, err := os.OpenFile(s.signers, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o640)
			if err != nil {
				lib.WriteError(w, http.StatusInternalServerError, "could not persist signer")
				return
			}
			defer f.Close()
			var l []string
			for t := range types {
				l = append(l, t)
			}
			sort.Strings(l)
			fmt.Fprintf(f, "%s=%s\n", in.DID, strings.Join(l, "|"))
		}
		s.allowed.add(in.DID, types)
	}
	lib.WriteJSON(w, http.StatusOK, map[string]any{"did": in.DID, "types": strings.Split(typeList(s.allowed[in.DID]), ", ")})
}

func (s *Server) Routes() http.Handler {
	mux := http.NewServeMux()
	// Internal: append a signed record; returns index + leaf hash.
	mux.HandleFunc("POST /v1/entries", s.auth(s.handleAppend))
	mux.HandleFunc("POST /v1/signers", s.auth(s.handleSigners))
	s.publicRoutes(mux)
	return lib.CORS(mux)
}

// PublicRoutes is the read-only surface and nothing else: no handler for a write is registered, so a
// request to it cannot append or register a signer whatever its method or token. It is what the
// internet-facing listener serves (LOG_PUBLIC_ADDR); the full Routes stay on LOG_ADDR, inside the
// cluster.
func (s *Server) PublicRoutes() http.Handler {
	mux := http.NewServeMux()
	s.publicRoutes(mux)
	return lib.CORS(mux)
}

func (s *Server) publicRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { w.Write([]byte("ok")) })
	mux.HandleFunc("GET /checkpoint", s.handleCheckpoint)
	mux.HandleFunc("GET /v1/entries", s.handleList)
	mux.HandleFunc("GET /v1/entries/{index}", s.handleGet)
	mux.HandleFunc("GET /tile/{level}/{index}", s.handleTile)
	mux.HandleFunc("GET /v1/proof/inclusion", s.handleInclusion)
	mux.HandleFunc("GET /v1/proof/consistency", s.handleConsistency)
}

func (s *Server) handleAppend(w http.ResponseWriter, r *http.Request) {
	var rec lib.Record
	if !lib.ReadJSON(w, r, &rec) {
		return
	}
	if !s.known(rec.Signer) {
		log.Printf("log: refused %s from unknown signer %s", rec.Type, rec.Signer)
		lib.WriteError(w, http.StatusForbidden, "signer is not allowed to append to this log")
		return
	}
	// An unknown type is not a binding question: Append rejects it as a bad record (400).
	if lib.RecordTypes[rec.Type] && !s.permits(rec.Signer, rec.Type) {
		s.mu.RLock()
		bound := typeList(s.allowed[rec.Signer])
		s.mu.RUnlock()
		log.Printf("log: refused %s from signer %s: bound to %s", rec.Type, rec.Signer, bound)
		lib.WriteError(w, http.StatusForbidden, "signer is not bound to record type "+rec.Type+" (allowed: "+bound+")")
		return
	}
	if err := s.checkAttested(r, rec); err != nil {
		lib.WriteError(w, http.StatusForbidden, err.Error())
		return
	}
	e, dup, err := s.log.Append(rec)
	switch {
	case errors.Is(err, ErrBadRecord):
		lib.WriteError(w, http.StatusBadRequest, err.Error())
	case err != nil:
		lib.WriteError(w, http.StatusInternalServerError, "append failed")
	default:
		status := http.StatusCreated
		if dup {
			status = http.StatusOK
		}
		if !dup {
			if subj := events.LogSubject(rec.Type); subj != "" {
				s.events.Publish(subj, events.LogAppended{Index: e.Index, Type: rec.Type, Subject: rec.Subject, LeafHash: e.LeafHash, Signer: rec.Signer})
			}
		}
		lib.WriteJSON(w, status, lib.AppendResult{Index: e.Index, LeafHash: e.LeafHash})
	}
}

// checkAttested refuses an aws-nitro receipt that the API did not vouch for, so a holder of only the
// shared append token cannot put an unverified "hardware-attested" claim in the log.
func (s *Server) checkAttested(r *http.Request, rec lib.Record) error {
	if rec.Type != "inference.receipt" {
		return nil
	}
	if mode, _ := rec.Body["mode"].(string); mode != "aws-nitro" {
		return nil
	}
	got := r.Header.Get(lib.AttestedByHeader)
	if s.attestedTk == "" || subtle.ConstantTimeCompare([]byte(got), []byte(s.attestedTk)) != 1 {
		return errors.New("an aws-nitro receipt is accepted only from the service that verified its attestation")
	}
	return nil
}

func (s *Server) handleCheckpoint(w http.ResponseWriter, _ *http.Request) {
	cp, err := s.log.CheckpointE()
	if err != nil {
		// The log's signing key (KMS) is unavailable. Say so plainly rather than serve an unsigned head.
		log.Printf("log: cannot sign checkpoint: %v", err)
		lib.WriteError(w, http.StatusServiceUnavailable, "cannot sign checkpoint: the log signing key is unavailable")
		return
	}
	lib.WriteJSON(w, http.StatusOK, cp)
}

func (s *Server) handleGet(w http.ResponseWriter, r *http.Request) {
	i, err := strconv.ParseUint(r.PathValue("index"), 10, 64)
	if err != nil {
		lib.WriteError(w, http.StatusBadRequest, "bad index")
		return
	}
	e, ok := s.log.Get(i)
	if !ok {
		lib.WriteError(w, http.StatusNotFound, "no such entry")
		return
	}
	lib.WriteJSON(w, http.StatusOK, e)
}

func (s *Server) handleList(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	from, _ := strconv.ParseUint(q.Get("from"), 10, 64)
	limit, err := strconv.Atoi(q.Get("limit"))
	if err != nil || limit < 1 || limit > 500 {
		limit = 100
	}
	lib.WriteJSON(w, http.StatusOK, map[string]any{
		"size":    s.log.Size(),
		"entries": s.log.List(from, limit, q.Get("subject"), q.Get("type")),
	})
}

func (s *Server) handleTile(w http.ResponseWriter, r *http.Request) {
	level, e1 := strconv.ParseUint(r.PathValue("level"), 10, 64)
	index, e2 := strconv.ParseUint(r.PathValue("index"), 10, 64)
	if e1 != nil || e2 != nil {
		lib.WriteError(w, http.StatusBadRequest, "bad tile path")
		return
	}
	data, full, err := s.log.Tile(level, index)
	if err != nil {
		lib.WriteError(w, http.StatusNotFound, err.Error())
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	if full {
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	} else {
		w.Header().Set("Cache-Control", "no-cache")
	}
	w.Write(data)
}

func (s *Server) handleInclusion(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	index, err := strconv.ParseUint(q.Get("index"), 10, 64)
	if err != nil {
		lib.WriteError(w, http.StatusBadRequest, "index is required")
		return
	}
	size := s.log.Size()
	if v := q.Get("size"); v != "" {
		if size, err = strconv.ParseUint(v, 10, 64); err != nil {
			lib.WriteError(w, http.StatusBadRequest, "bad size")
			return
		}
	}
	p, err := s.log.Inclusion(index, size)
	if err != nil {
		lib.WriteError(w, http.StatusBadRequest, err.Error())
		return
	}
	lib.WriteJSON(w, http.StatusOK, p)
}

func (s *Server) handleConsistency(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	from, e1 := strconv.ParseUint(q.Get("from"), 10, 64)
	to, e2 := strconv.ParseUint(q.Get("to"), 10, 64)
	if e1 != nil || e2 != nil {
		lib.WriteError(w, http.StatusBadRequest, "from and to are required")
		return
	}
	p, err := s.log.Consistency(from, to)
	if err != nil {
		lib.WriteError(w, http.StatusBadRequest, err.Error())
		return
	}
	lib.WriteJSON(w, http.StatusOK, p)
}

// auth guards the write endpoints with the internal token, following rotation when the token
// comes from Secrets Manager.
func (s *Server) auth(next http.HandlerFunc) http.HandlerFunc {
	if s.appendSrc != nil {
		return lib.BearerAuthSource(s.appendSrc, next)
	}
	return lib.BearerAuth(s.appendTk, next)
}
