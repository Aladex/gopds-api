package models

import "testing"

// Every status is open or final, never both; the sets are the schema's.
func TestRequestStatusSets(t *testing.T) {
	open := map[RequestStatus]bool{RequestWaiting: true, RequestClaimed: true, RequestBought: true}
	if len(RequestStatuses()) != 8 {
		t.Fatalf("%d statuses, want the schema's 8", len(RequestStatuses()))
	}
	for _, s := range RequestStatuses() {
		if !s.Valid() {
			t.Errorf("%s is not valid", s)
		}
		if s.IsOpen() != open[s] {
			t.Errorf("%s open = %v", s, s.IsOpen())
		}
		if s.IsFinal() == s.IsOpen() {
			t.Errorf("%s is open %v and final %v", s, s.IsOpen(), s.IsFinal())
		}
	}
	if RequestStatus("lost").Valid() || RequestStatus("lost").IsOpen() || RequestStatus("lost").IsFinal() {
		t.Error("an unknown status passes")
	}
}

// A reason class belongs to one closing status; «other» to both.
func TestRequestReasonClassesBelongToTheirStatus(t *testing.T) {
	for _, c := range []RequestReasonClass{ReasonNoEbook, ReasonRegion, ReasonTooExpensive, ReasonOther} {
		if !c.ValidFor(RequestNotPossible) {
			t.Errorf("%s refused for not_possible", c)
		}
	}
	for _, c := range []RequestReasonClass{ReasonNotABook, ReasonDuplicate, ReasonRudeOrAd, ReasonBanned, ReasonOther} {
		if !c.ValidFor(RequestRemoved) {
			t.Errorf("%s refused for removed", c)
		}
	}
	if ReasonRegion.ValidFor(RequestRemoved) || ReasonBanned.ValidFor(RequestNotPossible) {
		t.Error("a class of one status passes for the other")
	}
	if ReasonOther.ValidFor(RequestWaiting) {
		t.Error("a reason passes for an open status")
	}
}
