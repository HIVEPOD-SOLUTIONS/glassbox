package main

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"glassbox/lib"
	"glassbox/lib/events"
)

func TestAppendPublishesAnEventOnlyForNewRecords(t *testing.T) {
	srv, api := newTestServer(t, t.TempDir())
	ev, mem := events.NewMemory("log")
	t.Cleanup(ev.Close)
	srv.events = ev
	h := srv.Routes()

	rec := signed(t, api, "donation_1", 5)
	if w := post(t, h, rec, "tok"); w.Code != http.StatusCreated {
		t.Fatalf("append: %d %s", w.Code, w.Body)
	}
	got := mem.Wait(1)
	if len(got) != 1 || got[0].Subject != "glassbox.log.donation.received" {
		t.Fatalf("%v", events.Subjects(got))
	}
	var body events.LogAppended
	if err := json.Unmarshal(got[0].Data, &body); err != nil || body.Type != "donation.received" || body.Subject != "donation_1" || body.LeafHash == "" || body.Signer != api.DID {
		t.Fatalf("%+v %v", body, err)
	}
	// The record's content (the amount) is not in the event: it only points to the log.
	if strings.Contains(string(got[0].Data), "amount") {
		t.Fatalf("the event repeats the record's content: %s", got[0].Data)
	}
	// The same record again is a duplicate (200) and says nothing new.
	if w := post(t, h, rec, "tok"); w.Code != http.StatusOK {
		t.Fatalf("duplicate: %d", w.Code)
	}
	if n := len(mem.Settle()); n != 1 {
		t.Fatalf("a duplicate left %d events in all", n)
	}
}

func TestARefusedRecordPublishesNothing(t *testing.T) {
	srv, _ := newTestServer(t, t.TempDir())
	ev, mem := events.NewMemory("log")
	t.Cleanup(ev.Close)
	srv.events = ev
	rec := signed(t, lib.DevSigner("stranger"), "donation_2", 1)
	if w := post(t, srv.Routes(), rec, "tok"); w.Code != http.StatusForbidden {
		t.Fatalf("an unknown signer: %d", w.Code)
	}
	if n := len(mem.Settle()); n != 0 {
		t.Fatalf("a refused record published %d events", n)
	}
}

// With no publisher at all (the default), appending is exactly as before.
func TestAppendWorksWithoutAPublisher(t *testing.T) {
	srv, api := newTestServer(t, t.TempDir())
	if srv.events != nil {
		t.Fatal("tests start without a publisher")
	}
	if w := post(t, srv.Routes(), signed(t, api, "donation_3", 1), "tok"); w.Code != http.StatusCreated {
		t.Fatalf("%d", w.Code)
	}
}
