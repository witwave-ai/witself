package local

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

type publicationAccount struct {
	name  string
	id    string
	email string
	route Route
}

type publicationSnapshot [2]publicationAccount

type publicationObservation struct {
	config *Config
	err    error
}

func TestStandaloneRoutePublicationSnapshots(t *testing.T) {
	beforeError := errors.New("publication refused before replacement")
	afterError := errors.New("publication reported failure after replacement")
	for _, tc := range []struct {
		name    string
		replace bool
		wantErr error
	}{
		{name: "before_rename_error", wantErr: beforeError},
		{name: "committed", replace: true},
		{name: "after_rename_error", replace: true, wantErr: afterError},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := publicationConfigPath(t)
			oldConfig := &Config{Accounts: map[string]Account{
				"first":  {ID: "first-prior", Email: "first-prior@example.invalid", Route: &Route{Kind: "local", Endpoint: "http://127.0.0.1:31001"}},
				"second": {ID: "second-prior", Email: "second-prior@example.invalid", Route: &Route{Kind: "local", Endpoint: "http://127.0.0.1:31002"}},
			}}
			newConfig := &Config{Accounts: map[string]Account{
				"first":  {ID: "first-next", Email: "first-next@example.invalid", Route: &Route{Kind: "local", Endpoint: "http://127.0.0.1:31003"}},
				"second": {ID: "second-next", Email: "second-next@example.invalid", Route: &Route{Kind: "local", Endpoint: "http://127.0.0.1:31004"}},
			}}
			prior := publicationSnapshot{
				{name: "first", id: "first-prior", email: "first-prior@example.invalid", route: Route{Kind: "local", Endpoint: "http://127.0.0.1:31001"}},
				{name: "second", id: "second-prior", email: "second-prior@example.invalid", route: Route{Kind: "local", Endpoint: "http://127.0.0.1:31002"}},
			}
			next := publicationSnapshot{
				{name: "first", id: "first-next", email: "first-next@example.invalid", route: Route{Kind: "local", Endpoint: "http://127.0.0.1:31003"}},
				{name: "second", id: "second-next", email: "second-next@example.invalid", route: Route{Kind: "local", Endpoint: "http://127.0.0.1:31004"}},
			}
			if err := write(oldConfig); err != nil {
				t.Fatal("prior configuration write failed")
			}
			oldBytes := publicationReadFile(t, path)

			var calls int
			var stagedBytes []byte
			var before, replaced [2]publicationObservation
			err := writeWithRename(newConfig, func(temp, destination string) error {
				calls++
				if destination != path || temp == path || filepath.Dir(temp) != filepath.Dir(path) {
					t.Fatal("unexpected publication paths")
				}
				stagedBytes = publicationReadFile(t, temp)
				var staged Config
				if err := json.Unmarshal(stagedBytes, &staged); err != nil {
					t.Fatal("staged snapshot decode failed")
				}
				publicationCheckSnapshot(t, "staged snapshot", &staged, next)

				before = publicationLoadPair()
				publicationCheckPair(t, "prior binding before replacement", before, prior)
				if !tc.replace {
					return beforeError
				}
				if err := os.Rename(temp, destination); err != nil {
					t.Fatal("publication replacement failed")
				}
				replaced = publicationLoadPair()
				publicationCheckPair(t, "new binding before return", replaced, next)
				return tc.wantErr
			})
			if calls != 1 {
				t.Fatal("expected exactly one publication callback")
			}
			after := publicationLoadPair()
			if tc.replace {
				publicationCheckPair(t, "new binding after return", after, next)
				publicationCheckPair(t, "retained new binding", replaced, next)
				if !bytes.Equal(publicationReadFile(t, path), stagedBytes) {
					t.Error("published bytes differ from staged bytes")
				}
			} else {
				publicationCheckPair(t, "prior binding after return", after, prior)
				if !bytes.Equal(publicationReadFile(t, path), oldBytes) {
					t.Error("prior bytes changed after precommit failure")
				}
			}
			publicationCheckPair(t, "retained prior binding", before, prior)
			if err != tc.wantErr {
				t.Error("publication result did not match expected error")
			}
			entries, err := os.ReadDir(filepath.Dir(path))
			if err != nil || len(entries) != 1 || entries[0].Name() != filepath.Base(path) {
				t.Fatal("publication directory did not contain exactly the destination")
			}
		})
	}
}

func TestStandaloneRoutePublicationSetClear(t *testing.T) {
	publicationConfigPath(t)
	seed := &Config{Accounts: map[string]Account{
		"first":  {ID: "first-id", Email: "first@example.invalid", Route: &Route{Kind: "local", Endpoint: "http://127.0.0.1:32001"}},
		"second": {ID: "second-id", Email: "second@example.invalid", Route: &Route{Kind: "local", Endpoint: "http://127.0.0.1:32002"}},
	}}
	prior := publicationSnapshot{
		{name: "first", id: "first-id", email: "first@example.invalid", route: Route{Kind: "local", Endpoint: "http://127.0.0.1:32001"}},
		{name: "second", id: "second-id", email: "second@example.invalid", route: Route{Kind: "local", Endpoint: "http://127.0.0.1:32002"}},
	}
	changed := prior
	changed[0].route.Endpoint = "http://127.0.0.1:32003"
	cleared := changed
	cleared[0].route = Route{}

	if err := write(seed); err != nil {
		t.Fatal("set and clear configuration seed failed")
	}
	before := publicationLoadPair()
	publicationCheckPair(t, "before set", before, prior)
	if err := SetRoute("first", &Route{Kind: "local", Endpoint: "http://127.0.0.1:32003"}); err != nil {
		t.Fatal("set route failed")
	}
	set := publicationLoadPair()
	publicationCheckPair(t, "changed endpoint", set, changed)
	publicationCheckPair(t, "retained binding after set", before, prior)
	if err := SetRoute("first", nil); err != nil {
		t.Fatal("clear route failed")
	}
	clearedPair := publicationLoadPair()
	publicationCheckPair(t, "cleared route", clearedPair, cleared)
	publicationCheckPair(t, "retained prior binding after clear", before, prior)
	publicationCheckPair(t, "retained changed endpoint after clear", set, changed)
}

func publicationConfigPath(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("WITSELF_HOME", home)
	gotHome, err := Home()
	if err != nil || gotHome != home {
		t.Fatal("publication home isolation failed")
	}
	want := filepath.Join(home, "config.json")
	got, err := configPath()
	if err != nil || got != want {
		t.Fatal("publication configuration escaped the isolated home")
	}
	return want
}

func publicationReadFile(t *testing.T, path string) []byte {
	t.Helper()
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() {
		t.Fatal("publication file is missing or nonregular")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal("publication file read failed")
	}
	return data
}

func publicationLoadPair() [2]publicationObservation {
	var observations [2]publicationObservation
	var ready, finished sync.WaitGroup
	start := make(chan struct{})
	ready.Add(len(observations))
	for i := range observations {
		finished.Go(func() {
			ready.Done()
			<-start
			observations[i].config, observations[i].err = Load()
		})
	}
	ready.Wait()
	close(start)
	finished.Wait()
	return observations
}

func publicationCheckPair(t *testing.T, phase string, pair [2]publicationObservation, want publicationSnapshot) {
	t.Helper()
	for i, observation := range pair {
		label := fmt.Sprintf("%s reader %d", phase, i+1)
		if observation.err != nil {
			t.Errorf("%s load failed", label)
			continue
		}
		publicationCheckSnapshot(t, label, observation.config, want)
	}
}

func publicationCheckSnapshot(t *testing.T, phase string, got *Config, want publicationSnapshot) {
	t.Helper()
	if got == nil || len(got.Accounts) == 0 {
		t.Errorf("%s returned an empty binding", phase)
		return
	}
	if len(got.Accounts) != len(want) {
		t.Errorf("%s account count mismatch", phase)
	}
	for i, account := range want {
		actual, ok := got.Accounts[account.name]
		if !ok {
			t.Errorf("%s account %d missing", phase, i+1)
			continue
		}
		if actual.ID != account.id || actual.Email != account.email {
			t.Errorf("%s account %d identity tuple mismatch", phase, i+1)
		}
		if account.route == (Route{}) {
			if actual.Route != nil {
				t.Errorf("%s account %d route is still set", phase, i+1)
			}
		} else if actual.Route == nil || *actual.Route != account.route {
			t.Errorf("%s account %d route tuple mismatch", phase, i+1)
		}
	}
}
