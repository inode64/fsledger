package inbound_test

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/inode64/fsledger/internal/inbound"
)

func interruptedTemporary(state fixture, plan *inbound.Plan) string {
	return filepath.Join(state.source, ".fsledger-inbound-"+plan.ID+"-"+strconv.Itoa(plan.Done))
}

func TestResumeConflictRemovesInterruptedTemporary(t *testing.T) {
	t.Parallel()
	state := newFixture(t)
	write(t, state.archived("a"), "remote a")
	write(t, state.archived("b"), "remote b")

	plan, err := state.prepare(t)
	if err != nil {
		t.Fatal(err)
	}

	// The first replacement was saved, then a crash interrupted the second one.
	write(t, filepath.Join(state.source, "a"), "remote a")

	plan.Done = 1
	temporary := interruptedTemporary(state, plan)
	write(t, temporary, "remote b")
	write(t, filepath.Join(state.source, "a"), "edited before recovery")

	err = plan.Apply(t.Context(), state.repository, func() error { return nil })
	if !errors.Is(err, inbound.ErrConflict) {
		t.Fatal("recovery overwrote a completed path", err)
	}

	_, err = os.Lstat(temporary)
	if !errors.Is(err, os.ErrNotExist) {
		t.Fatal("conflicting recovery left remote content in the source tree", err)
	}

	assertContent(t, filepath.Join(state.source, "b"), "initial")
}

// Another boot or a new mount namespace gives the same mounts other identifiers, and another boot may number their
// devices anew, so a journal that kept them could never be finished.
func TestJournalSurvivesNewMountIdentifiers(t *testing.T) {
	t.Parallel()
	state := newFixture(t)
	write(t, state.archived("a"), "remote a")
	write(t, state.archived("b"), "remote b")

	plan, err := state.prepare(t)
	if err != nil {
		t.Fatal(err)
	}

	write(t, filepath.Join(state.source, "a"), "remote a")

	plan.Done = 1
	temporary := interruptedTemporary(state, plan)
	write(t, temporary, "remote b")

	for index := range plan.Roots {
		plan.Roots[index].Mount++
		plan.Roots[index].Device++
	}

	journal, err := json.Marshal(plan)
	if err != nil {
		t.Fatal(err)
	}

	var recovered inbound.Plan

	err = json.Unmarshal(journal, &recovered)
	if err != nil {
		t.Fatal(err)
	}

	err = recovered.Apply(t.Context(), state.repository, func() error { return nil })
	if err != nil {
		t.Fatal("journal not recovered", err)
	}

	assertContent(t, filepath.Join(state.source, "b"), "remote b")

	_, err = os.Lstat(temporary)
	if !errors.Is(err, os.ErrNotExist) {
		t.Fatal("interrupted replacement left behind", err)
	}

	// Within one process both are still compared.
	for name, identifier := range map[string]*uint64{
		"mount": &recovered.Roots[0].Mount, "device": &recovered.Roots[0].Device,
	} {
		*identifier++

		err = recovered.CheckRoots()
		if !errors.Is(err, inbound.ErrConflict) {
			t.Error("root accepted on another", name, err)
		}

		*identifier--
	}
}

func TestClearTemporaryNeverCreatesParents(t *testing.T) {
	t.Parallel()
	state := newFixture(t)
	write(t, state.archived("nested/new"), "remote")

	plan, err := state.prepare(t)
	if err != nil {
		t.Fatal(err)
	}

	err = plan.ClearTemporary()
	if err != nil {
		t.Fatal(err)
	}

	_, err = os.Lstat(filepath.Join(state.source, "nested"))
	if !errors.Is(err, os.ErrNotExist) {
		t.Fatal("abandoning an unstarted plan created its parent", err)
	}
}
