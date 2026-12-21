package drive_test

import (
	"encoding/json/v2"
	"strings"
	"testing"

	"github.com/qiushiyan/drive/internal/batch"
	"github.com/qiushiyan/drive/internal/drive"
)

// A document leaves out what there is none of: the driver of an action whose
// driver has gone, a tick the owner did not give, the pull request of a change
// merged without one.
func TestADocumentLeavesOutWhatThereIsNoneOf(t *testing.T) {
	st := &drive.Status{InFlight: []drive.InFlight{{Kind: batch.KindSendIntent, Session: "S1"}},
		Asks: []*batch.Ask{{ID: "A1", Said: &batch.Standing{Reply: "R1"}}}}
	m := &drive.Metrics{Merged: []drive.MergedPR{{Repo: "/w/tool", Branch: "feat/x"}}}
	doc, err := json.Marshal([]any{st.JSON(), m.JSON()})
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{`"in_flight":[{`, `"owner_reply":{`, `"merged":[{`} {
		if !strings.Contains(string(doc), key) {
			t.Fatalf("no %s in %s", key, doc)
		}
	}
	for _, key := range []string{`"driver_pid":`, `"recommended":`, `"number":`} {
		if strings.Contains(string(doc), key) {
			t.Errorf("%s stands in %s", key, doc)
		}
	}
}
