package main

import (
	"context"
	"errors"
	"testing"

	"github.com/witwave-ai/witself/internal/client"
)

type standaloneVisibilityGeneration string

const (
	standaloneVisibilityFirst  standaloneVisibilityGeneration = "first"
	standaloneVisibilitySecond standaloneVisibilityGeneration = "second"
)

type standaloneVisibilityObservation struct {
	preflight     *client.MemoryCurationPreflight
	preflightErr  error
	selfErr       error
	transcriptErr error
	factErr       error
}

func (f standaloneRestartFixture) verifyNarrowedVisibility(ctx context.Context, t *testing.T, api, transcriptID string, generation standaloneVisibilityGeneration) {
	t.Helper()
	preflight, preflightErr := client.GetMemoryCurationPreflight(ctx, api, f.narrowed)
	_, selfErr := client.GetSelf(ctx, api, f.narrowed, client.SelfOptions{})
	_, transcriptErr := client.GetTranscript(ctx, api, f.narrowed, transcriptID)
	_, factErr := client.GetFact(ctx, api, f.narrowed, "self", standaloneFactPredicate)
	observation := standaloneVisibilityObservation{
		preflight: preflight, preflightErr: preflightErr,
		selfErr: selfErr, transcriptErr: transcriptErr, factErr: factErr,
	}
	if failure := observation.firstFailure(generation, f.identity); failure != "" {
		t.Fatal(failure)
	}
}

func (o standaloneVisibilityObservation) firstFailure(generation standaloneVisibilityGeneration, expected client.SelfIdentity) string {
	prefix := string(generation) + " "
	if o.preflightErr != nil {
		return prefix + "preflight " + standaloneVisibilityErrorClass(o.preflightErr)
	}
	if o.preflight == nil {
		return prefix + "preflight missing_response"
	}
	principal := o.preflight.Principal
	for _, field := range []struct{ name, got, want string }{
		{"account_id", principal.AccountID, expected.AccountID},
		{"realm_id", principal.RealmID, expected.RealmID},
		{"agent_id", principal.AgentID, expected.AgentID},
		{"agent_name", principal.AgentName, expected.AgentName},
	} {
		switch {
		case field.got == "":
			return prefix + "preflight missing_field " + field.name
		case field.got != field.want:
			return prefix + "preflight wrong_principal " + field.name
		}
	}
	if o.preflight.Credential.AccessProfile != "curator-preview" {
		return prefix + "preflight wrong_profile"
	}
	for _, read := range []struct {
		operation string
		err       error
	}{
		{"self", o.selfErr},
		{"transcript", o.transcriptErr},
		{"fact", o.factErr},
	} {
		if class := standaloneVisibilityErrorClass(read.err); class != "forbidden" {
			return prefix + read.operation + " " + class
		}
	}
	return ""
}

func standaloneVisibilityErrorClass(err error) string {
	switch {
	case err == nil:
		return "unexpected_success"
	case errors.Is(err, client.ErrForbidden):
		return "forbidden"
	case errors.Is(err, client.ErrUnauthorized):
		return "unauthorized"
	case errors.Is(err, client.ErrNotFound):
		return "not_found"
	case errors.Is(err, client.ErrConflict):
		return "conflict"
	default:
		return "other"
	}
}

func TestStandaloneRestartVisibility(t *testing.T) {
	expected := client.SelfIdentity{
		AccountID: "synthetic-account", RealmID: "synthetic-realm", RealmName: "synthetic-realm-name",
		AgentID: "synthetic-agent", AgentName: "synthetic-agent-name",
	}
	valid := func() standaloneVisibilityObservation {
		return standaloneVisibilityObservation{
			preflight: &client.MemoryCurationPreflight{
				Principal: client.MemoryCurationPreflightPrincipal{
					AccountID: expected.AccountID, RealmID: expected.RealmID,
					AgentID: expected.AgentID, AgentName: expected.AgentName,
				},
				Credential: client.MemoryCurationPreflightCredential{AccessProfile: "curator-preview"},
			},
			selfErr: client.ErrForbidden, transcriptErr: client.ErrForbidden, factErr: client.ErrForbidden,
		}
	}
	check := func(t *testing.T, generation standaloneVisibilityGeneration, o standaloneVisibilityObservation, want string) {
		t.Helper()
		if o.firstFailure(generation, expected) != want {
			t.Fatalf("diagnostic differs from expected fixed label %q", want)
		}
	}
	t.Run("valid", func(t *testing.T) {
		check(t, standaloneVisibilityFirst, valid(), "")
	})
	t.Run("missing_response", func(t *testing.T) {
		o := valid()
		o.preflight = nil
		check(t, standaloneVisibilityFirst, o, "first preflight missing_response")
	})
	for _, row := range []struct{ name, replacement string }{
		{"missing_field", ""},
		{"wrong_principal", "different"},
	} {
		t.Run(row.name, func(t *testing.T) {
			for _, field := range []struct {
				name        string
				selectField func(*client.MemoryCurationPreflightPrincipal) *string
			}{
				{"account_id", func(p *client.MemoryCurationPreflightPrincipal) *string { return &p.AccountID }},
				{"realm_id", func(p *client.MemoryCurationPreflightPrincipal) *string { return &p.RealmID }},
				{"agent_id", func(p *client.MemoryCurationPreflightPrincipal) *string { return &p.AgentID }},
				{"agent_name", func(p *client.MemoryCurationPreflightPrincipal) *string { return &p.AgentName }},
			} {
				o := valid()
				*field.selectField(&o.preflight.Principal) = row.replacement
				check(t, standaloneVisibilityFirst, o, "first preflight "+row.name+" "+field.name)
			}
		})
	}
	t.Run("wrong_profile", func(t *testing.T) {
		for _, profile := range []string{"", "full", "Curator-preview"} {
			o := valid()
			o.preflight.Credential.AccessProfile = profile
			check(t, standaloneVisibilityFirst, o, "first preflight wrong_profile")
		}
	})
	errorCases := []struct {
		err   error
		class string
	}{
		{client.ErrUnauthorized, "unauthorized"},
		{client.ErrNotFound, "not_found"},
		{client.ErrConflict, "conflict"},
		{client.ErrBadRequest, "other"},
	}
	t.Run("preflight_error", func(t *testing.T) {
		o := valid()
		o.preflightErr = client.ErrForbidden
		check(t, standaloneVisibilityFirst, o, "first preflight forbidden")
		for _, row := range errorCases {
			o.preflightErr = row.err
			check(t, standaloneVisibilityFirst, o, "first preflight "+row.class)
		}
	})
	for _, read := range []struct {
		name      string
		selectErr func(*standaloneVisibilityObservation) *error
	}{
		{"self", func(o *standaloneVisibilityObservation) *error { return &o.selfErr }},
		{"transcript", func(o *standaloneVisibilityObservation) *error { return &o.transcriptErr }},
		{"fact", func(o *standaloneVisibilityObservation) *error { return &o.factErr }},
	} {
		t.Run(read.name, func(t *testing.T) {
			o := valid()
			*read.selectErr(&o) = nil
			check(t, standaloneVisibilityFirst, o, "first "+read.name+" unexpected_success")
			for _, row := range errorCases {
				*read.selectErr(&o) = row.err
				check(t, standaloneVisibilityFirst, o, "first "+read.name+" "+row.class)
			}
		})
	}
	t.Run("generation", func(t *testing.T) {
		o := valid()
		o.preflight = nil
		check(t, standaloneVisibilityFirst, o, "first preflight missing_response")
		check(t, standaloneVisibilitySecond, o, "second preflight missing_response")
	})
}
