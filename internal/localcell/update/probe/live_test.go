package probe

import (
	"bytes"
	"encoding/base64"
	"math"
	"strconv"
	"strings"
	"testing"
	"time"
)

type liveFixture struct {
	judge   *LiveJudge
	plan    LivePlan
	start   time.Time
	answers map[string]Answer
	rounds  [BeforeCommit + 1]string
}

func liveFixturePlan() (LivePlan, time.Time) {
	start := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	peer := Peer{Network: "unix", Address: AddressFingerprint("/private/candidate/.s.PGSQL.5432")}
	return LivePlan{
		Installation: "installation-1", Operation: "update-1", Generation: 4,
		Candidate: Candidate{
			Identity: "candidate-1", Database: "private_db", Role: "proof_reader",
			DefaultAccount: "99d3d288-9be3-4d78-88ef-e8160d3aaf59", Marker: "update-ABCDEFGHIJKLMNOPQRSTUVWXYZ",
		},
		Core: 18, Sync: 9, PostmasterStart: 1730000000000000,
		Server:           LiveRole{Image: "server-digest", Instance: "server-instance", Attempt: "attempt_abcdefghijklmnop", Peer: peer},
		Worker:           LiveRole{Image: "worker-digest", Instance: "worker-instance", Attempt: "attempt_bcdefghijklmnopq", Peer: peer},
		DeliveryDeadline: start.Add(time.Second), HoldDeadline: start.Add(time.Minute), SampleLimit: 2 * time.Second,
	}, start
}

func liveFixtureRandom() []byte {
	return append(bytes.Repeat([]byte{'s'}, 32), bytes.Repeat([]byte{'w'}, 32)...)
}

func newLiveFixture(t *testing.T) *liveFixture {
	t.Helper()
	random := append(liveFixtureRandom(), bytes.Repeat([]byte{'i'}, 32)...)
	random = append(random, bytes.Repeat([]byte{'c'}, 32)...)
	return newLiveFixtureWithRandom(t, bytes.NewReader(random))
}

func newLiveFixtureWithRandom(t *testing.T, random *bytes.Reader) *liveFixture {
	t.Helper()
	plan, start := liveFixturePlan()
	judge, reason := NewLiveJudge(plan, random)
	if reason != LiveOK || judge == nil {
		t.Fatalf("plan: got %v, want a judge", reason)
	}
	f := &liveFixture{judge: judge, plan: plan, start: start, answers: make(map[string]Answer)}
	for _, role := range []string{ServerRole, WorkerRole} {
		supplied, backend := plan.Server, int64(4321)
		if role == WorkerRole {
			supplied, backend = plan.Worker, 4322
		}
		grant, ok := judge.Grant(role)
		binding := grant.Binding
		if !ok {
			t.Fatalf("missing %s binding", role)
		}
		process := Process{Role: role, Image: supplied.Image, Instance: supplied.Instance}
		want := Binding{
			Installation: plan.Installation, Operation: plan.Operation, Generation: plan.Generation,
			Candidate: plan.Candidate, Process: process, Attempt: supplied.Attempt, Challenge: binding.Challenge,
		}
		if binding != want || grant.Expires != plan.DeliveryDeadline {
			t.Fatalf("%s grant differs from plan", role)
		}
		f.answers[role] = Answer{
			Version: Version, Binding: binding, Process: process,
			Proof: Proof{
				Candidate: plan.Candidate.Identity, Marker: plan.Candidate.Marker, Peer: supplied.Peer,
				Database: plan.Candidate.Database, Role: plan.Candidate.Role, SessionRole: plan.Candidate.Role,
				ReadOnly: true, BackendPID: backend, PostmasterStart: plan.PostmasterStart,
				Core: plan.Core, Sync: plan.Sync, DefaultAccount: plan.Candidate.DefaultAccount,
			},
		}
	}
	return f
}

func (f *liveFixture) acceptBoth(t *testing.T) {
	t.Helper()
	for _, role := range []string{ServerRole, WorkerRole} {
		if got := f.judge.AcceptAnswer(role, f.answers[role], f.start); got != LiveOK {
			t.Fatalf("%s answer: got %v, want accepted", role, got)
		}
	}
}

func TestLivePlanChallengeSource(t *testing.T) {
	plan, _ := liveFixturePlan()
	random := liveFixtureRandom()
	for _, row := range []struct {
		name   string
		random []byte
		want   LiveReason
	}{
		{"empty", nil, LiveChallengeFailed},
		{"short_first", random[:31], LiveChallengeFailed},
		{"missing_second", random[:32], LiveChallengeFailed},
		{"short_second", random[:63], LiveChallengeFailed},
		{"repeat", bytes.Repeat(random[:32], 2), LiveRepeatedChallenge},
	} {
		t.Run(row.name, func(t *testing.T) {
			judge, got := NewLiveJudge(plan, bytes.NewReader(row.random))
			if got != row.want || judge != nil {
				t.Fatalf("plan: got %v, want refusal %v and no judge", got, row.want)
			}
		})
	}
	reader := bytes.NewReader(append(random, '!'))
	judge, got := NewLiveJudge(plan, reader)
	if got != LiveOK || judge == nil || reader.Len() != 1 {
		t.Fatalf("plan: got %v with %d bytes unread, want one byte left after issuing two challenges", got, reader.Len())
	}
	server, _ := judge.Grant(ServerRole)
	worker, _ := judge.Grant(WorkerRole)
	if server.Binding.Challenge != base64.RawURLEncoding.EncodeToString(random[:32]) ||
		worker.Binding.Challenge != base64.RawURLEncoding.EncodeToString(random[32:]) {
		t.Fatal("bindings did not encode the separate 32-byte draws in role order")
	}
	if _, ok := judge.Grant("migrator"); ok {
		t.Fatal("issued a grant for an unplanned role")
	}
}

func TestLivePlanRefusals(t *testing.T) {
	for _, row := range []struct {
		name   string
		change func(*LivePlan)
	}{
		{"shared_instance", func(p *LivePlan) { p.Worker.Instance = p.Server.Instance }},
		{"shared_attempt", func(p *LivePlan) { p.Worker.Attempt = p.Server.Attempt }},
		{"missing_installation", func(p *LivePlan) { p.Installation = "" }},
		{"missing_operation", func(p *LivePlan) { p.Operation = "" }},
		{"invalid_operation_character", func(p *LivePlan) { p.Operation = "update:1" }},
		{"long_operation", func(p *LivePlan) { p.Operation = strings.Repeat("a", 129) }},
		{"low_generation", func(p *LivePlan) { p.Generation = 1 }},
		{"high_generation", func(p *LivePlan) { p.Generation = uint64(math.MaxInt) + 1 }},
		{"missing_candidate", func(p *LivePlan) { p.Candidate.Identity = "" }},
		{"missing_database", func(p *LivePlan) { p.Candidate.Database = "" }},
		{"missing_login", func(p *LivePlan) { p.Candidate.Role = "" }},
		{"missing_default_account", func(p *LivePlan) { p.Candidate.DefaultAccount = "" }},
		{"malformed_marker", func(p *LivePlan) { p.Candidate.Marker = "update-bad" }},
		{"missing_core", func(p *LivePlan) { p.Core = 0 }},
		{"missing_sync", func(p *LivePlan) { p.Sync = 0 }},
		{"missing_postmaster", func(p *LivePlan) { p.PostmasterStart = 0 }},
		{"missing_peer_network", func(p *LivePlan) { p.Worker.Peer.Network = "" }},
		{"missing_peer_address", func(p *LivePlan) { p.Worker.Peer.Address = "" }},
		{"raw_peer_address", func(p *LivePlan) { p.Worker.Peer.Address = "/private/candidate/.s.PGSQL.5432" }},
		{"alternate_peer_fingerprint", func(p *LivePlan) { p.Worker.Peer.Address += "\n" }},
		{"missing_image", func(p *LivePlan) { p.Worker.Image = "" }},
		{"missing_instance", func(p *LivePlan) { p.Worker.Instance = "" }},
		{"missing_attempt", func(p *LivePlan) { p.Worker.Attempt = "" }},
		{"invalid_attempt", func(p *LivePlan) { p.Worker.Attempt = "attempt_abcdefghijklmnopq" }},
		{"missing_delivery_deadline", func(p *LivePlan) { p.DeliveryDeadline = time.Time{} }},
		{"unordered_hold_deadline", func(p *LivePlan) { p.HoldDeadline = p.DeliveryDeadline }},
		{"missing_sample_limit", func(p *LivePlan) { p.SampleLimit = 0 }},
		{"sample_limit_over_program_timeout", func(p *LivePlan) { p.SampleLimit = updateProbeTimeout + time.Nanosecond }},
		{"path_in_identity", func(p *LivePlan) { p.Candidate.Identity = "candidate-1/private" }},
		{"oversized_evidence", func(p *LivePlan) { p.Candidate.Identity = strings.Repeat("i", 16<<10) }},
	} {
		t.Run(row.name, func(t *testing.T) {
			plan, _ := liveFixturePlan()
			row.change(&plan)
			judge, got := NewLiveJudge(plan, bytes.NewReader(liveFixtureRandom()))
			if got != LiveInvalidPlan || judge != nil {
				t.Fatalf("plan: got %v, want invalid plan", got)
			}
		})
	}
	t.Run("nil_source", func(t *testing.T) {
		plan, _ := liveFixturePlan()
		if judge, got := NewLiveJudge(plan, nil); got != LiveInvalidPlan || judge != nil {
			t.Fatalf("plan: got %v, want invalid plan for a missing source", got)
		}
	})
	t.Run("exact_limits", func(t *testing.T) {
		plan, _ := liveFixturePlan()
		plan.Operation, plan.Generation, plan.SampleLimit = strings.Repeat("a", 128), math.MaxInt, updateProbeTimeout
		if judge, got := NewLiveJudge(plan, bytes.NewReader(liveFixtureRandom())); got != LiveOK || judge == nil {
			t.Fatalf("plan at limits: got %v, want acceptance", got)
		}
	})
}

func TestLiveAnswerFields(t *testing.T) {
	rows := []struct {
		name   string
		change func(*Answer)
	}{
		{"version", func(a *Answer) { a.Version++ }},
		{"binding_installation", func(a *Answer) { a.Binding.Installation += "-other" }},
		{"binding_operation", func(a *Answer) { a.Binding.Operation += "-other" }},
		{"binding_attempt", func(a *Answer) { a.Binding.Attempt += "-other" }},
		{"binding_challenge", func(a *Answer) { a.Binding.Challenge += "-other" }},
		{"binding_generation", func(a *Answer) { a.Binding.Generation++ }},
		{"binding_process_role", func(a *Answer) { a.Binding.Process.Role = "migrator" }},
		{"binding_process_image", func(a *Answer) { a.Binding.Process.Image += "-other" }},
		{"binding_process_instance", func(a *Answer) { a.Binding.Process.Instance += "-other" }},
		{"binding_candidate_identity", func(a *Answer) { a.Binding.Candidate.Identity += "-other" }},
		{"binding_candidate_database", func(a *Answer) { a.Binding.Candidate.Database += "_other" }},
		{"binding_candidate_role", func(a *Answer) { a.Binding.Candidate.Role += "_other" }},
		{"binding_candidate_account", func(a *Answer) { a.Binding.Candidate.DefaultAccount = "f201b998-747c-4b50-836b-dae2df0528f2" }},
		{"binding_candidate_marker", func(a *Answer) { a.Binding.Candidate.Marker = "update-ZBCDEFGHIJKLMNOPQRSTUVWXYZ" }},
		{"process_role", func(a *Answer) { a.Process.Role = "migrator" }},
		{"process_image", func(a *Answer) { a.Process.Image += "-other" }},
		{"process_instance", func(a *Answer) { a.Process.Instance += "-other" }},
		{"proof_candidate", func(a *Answer) { a.Proof.Candidate += "-other" }},
		{"proof_marker", func(a *Answer) { a.Proof.Marker = "update-ZBCDEFGHIJKLMNOPQRSTUVWXYZ" }},
		{"proof_peer_network", func(a *Answer) { a.Proof.Peer.Network = "tcp" }},
		{"proof_peer_address", func(a *Answer) { a.Proof.Peer.Address += "-other" }},
		{"proof_database", func(a *Answer) { a.Proof.Database += "_other" }},
		{"proof_role", func(a *Answer) { a.Proof.Role += "_other" }},
		{"proof_session_role", func(a *Answer) { a.Proof.SessionRole += "_other" }},
		{"proof_read_only", func(a *Answer) { a.Proof.ReadOnly = false }},
		{"proof_no_backend", func(a *Answer) { a.Proof.BackendPID = 0 }},
		{"proof_negative_backend", func(a *Answer) { a.Proof.BackendPID = -4321 }},
		{"proof_backend_above_limit", func(a *Answer) { a.Proof.BackendPID = math.MaxInt32 + 1 }},
		{"proof_postmaster", func(a *Answer) { a.Proof.PostmasterStart++ }},
		{"proof_core", func(a *Answer) { a.Proof.Core++ }},
		{"proof_sync", func(a *Answer) { a.Proof.Sync++ }},
		{"proof_default_account", func(a *Answer) { a.Proof.DefaultAccount = "f201b998-747c-4b50-836b-dae2df0528f2" }},
	}
	for _, role := range []string{ServerRole, WorkerRole} {
		t.Run(role, func(t *testing.T) {
			for _, row := range rows {
				t.Run(row.name, func(t *testing.T) {
					f := newLiveFixture(t)
					answer := f.answers[role]
					row.change(&answer)
					want := LiveWrongAnswer
					if row.name == "binding_process_role" || row.name == "process_role" {
						want = LiveWrongRole
					}
					if got := f.judge.AcceptAnswer(role, answer, f.start); got != want {
						t.Fatalf("changed field: got %v, want %v", got, want)
					}
					if got := f.judge.AcceptAnswer(role, f.answers[role], f.start); got != want {
						t.Fatalf("correct answer after refusal: got %v, want the original refusal %v", got, want)
					}
				})
			}
		})
	}
}

// Only the answer can name the backend. Once accepted it is the one that every
// sample and the evidence carry, and the other role cannot share it.
func TestLiveAnswerBackend(t *testing.T) {
	for _, roles := range [][2]string{{ServerRole, WorkerRole}, {WorkerRole, ServerRole}} {
		first, second := roles[0], roles[1]
		t.Run(first, func(t *testing.T) {
			f := newLiveFixture(t)
			answer, other := f.answers[first], f.answers[second]
			answer.Proof.BackendPID, other.Proof.BackendPID = math.MaxInt32, 1
			if got := f.judge.AcceptAnswer(first, answer, f.start); got != LiveOK {
				t.Fatalf("named backend: got %v, want acceptance", got)
			}
			shared := other
			shared.Proof.BackendPID = answer.Proof.BackendPID
			if got := f.judge.AcceptAnswer(second, shared, f.start); got != LiveWrongAnswer {
				t.Fatalf("shared backend: got %v, want wrong answer", got)
			}

			f = newLiveFixture(t)
			for _, role := range []string{first, second} {
				named := other
				if role == first {
					named = answer
				}
				if got := f.judge.AcceptAnswer(role, named, f.start); got != LiveOK {
					t.Fatalf("answer of %s: got %v, want acceptance", role, got)
				}
			}
			raw := f.judge.Evidence().Bytes()
			if !bytes.Contains(raw, []byte(`"backend_pid":2147483647`)) || !bytes.Contains(raw, []byte(`"backend_pid":1,`)) {
				t.Fatal("the evidence does not carry the backend that the answer named")
			}
			if _, got := ReadLiveEvidence(raw); got != LiveOK {
				t.Fatalf("evidence with backends at both bounds: got %v, want valid evidence", got)
			}
			if _, got := f.judge.Ask(BeforeIntent, f.start); got != LiveOK {
				t.Fatalf("question: got %v, want acceptance", got)
			}
			sample := f.sample(first, BeforeIntent)
			if got := f.judge.AcceptSample(first, sample, f.start); got != LiveWrongSession {
				t.Fatalf("sample of another backend: got %v, want wrong session", got)
			}
		})
	}
}

func TestLiveAnswerOrder(t *testing.T) {
	t.Run("unknown_channel", func(t *testing.T) {
		f := newLiveFixture(t)
		if got := f.judge.AcceptAnswer("migrator", f.answers[ServerRole], f.start); got != LiveWrongRole {
			t.Fatalf("unknown channel: got %v, want wrong role", got)
		}
		if got := f.judge.AcceptAnswer(ServerRole, f.answers[ServerRole], f.start); got != LiveWrongRole {
			t.Fatalf("correct channel after refusal: got %v, want the original refusal", got)
		}
	})
	for _, first := range []string{ServerRole, WorkerRole} {
		second := WorkerRole
		if first == WorkerRole {
			second = ServerRole
		}
		t.Run(first, func(t *testing.T) {
			t.Run("both", func(t *testing.T) {
				f := newLiveFixture(t)
				if f.judge.Evidence().Bytes() != nil {
					t.Fatal("evidence before any answer")
				}
				if got := f.judge.AcceptAnswer(first, f.answers[first], f.start); got != LiveOK {
					t.Fatalf("first answer: got %v, want accepted", got)
				}
				if f.judge.Evidence().Bytes() != nil {
					t.Fatal("evidence after only one answer")
				}
				if got := f.judge.AcceptAnswer(second, f.answers[second], f.start); got != LiveOK {
					t.Fatalf("second answer: got %v, want accepted", got)
				}
				if f.judge.Evidence().Bytes() == nil {
					t.Fatal("no evidence after both answers")
				}
			})
			t.Run("duplicate", func(t *testing.T) {
				f := newLiveFixture(t)
				if got := f.judge.AcceptAnswer(first, f.answers[first], f.start); got != LiveOK {
					t.Fatalf("first answer: got %v, want accepted", got)
				}
				if got := f.judge.AcceptAnswer(first, f.answers[first], f.start); got != LiveDuplicateAnswer {
					t.Fatalf("duplicate: got %v, want duplicate answer", got)
				}
				if got := f.judge.AcceptAnswer(second, f.answers[second], f.start); got != LiveDuplicateAnswer {
					t.Fatalf("remaining role after refusal: got %v, want the original refusal", got)
				}
			})
			t.Run("other_role", func(t *testing.T) {
				f := newLiveFixture(t)
				if got := f.judge.AcceptAnswer(first, f.answers[second], f.start); got != LiveWrongRole {
					t.Fatalf("other role on this channel: got %v, want wrong role", got)
				}
				if got := f.judge.AcceptAnswer(first, f.answers[first], f.start); got != LiveWrongRole {
					t.Fatalf("correct role after refusal: got %v, want the original refusal", got)
				}
			})
		})
	}
}

func TestLiveAnswerDeadline(t *testing.T) {
	for _, role := range []string{ServerRole, WorkerRole} {
		t.Run(role, func(t *testing.T) {
			for _, row := range []struct {
				name   string
				offset time.Duration
				want   LiveReason
			}{
				{"one_ns_before", -time.Nanosecond, LiveOK},
				{"at", 0, LiveLateAnswer},
				{"one_ns_after", time.Nanosecond, LiveLateAnswer},
			} {
				t.Run(row.name, func(t *testing.T) {
					f := newLiveFixture(t)
					grant, _ := f.judge.Grant(role)
					if got := f.judge.AcceptAnswer(role, f.answers[role], grant.Expires.Add(row.offset)); got != row.want {
						t.Fatalf("answer deadline: got %v, want %v", got, row.want)
					}
					if row.want != LiveOK {
						if got := f.judge.AcceptAnswer(role, f.answers[role], f.plan.DeliveryDeadline.Add(-time.Nanosecond)); got != row.want {
							t.Fatalf("backdated answer after refusal: got %v, want the original refusal %v", got, row.want)
						}
					}
				})
			}
		})
	}
}

func (f *liveFixture) sample(role string, moment LiveMoment) Sample {
	a := f.answers[role]
	p := a.Proof
	return Sample{Version: a.Version, Binding: a.Binding, Sequence: uint64(moment), Round: f.rounds[moment],
		BackendPID: p.BackendPID, PostmasterStart: p.PostmasterStart, Marker: p.Marker,
		Database: p.Database, Role: p.Role, SessionRole: p.SessionRole, ReadOnly: p.ReadOnly}
}

func (f *liveFixture) ask(t *testing.T, moment LiveMoment, at time.Time) {
	t.Helper()
	request, reason := f.judge.Ask(moment, at)
	if reason != LiveOK || request.Kind != RequestSample || !validProofFingerprint(request.Round) {
		t.Fatalf("ask %d: got reason %v, want a sample request with a round", moment, reason)
	}
	f.rounds[moment] = request.Round
}

func (f *liveFixture) acceptSample(t *testing.T, role string, moment LiveMoment, at time.Time) {
	t.Helper()
	if reason := f.judge.AcceptSample(role, f.sample(role, moment), at); reason != LiveOK {
		t.Fatalf("accept %s sample in %d: got %v, want accepted", role, moment, reason)
	}
}

func (f *liveFixture) completeRound(t *testing.T, moment LiveMoment, at time.Time) {
	t.Helper()
	f.ask(t, moment, at)
	f.acceptSample(t, ServerRole, moment, at)
	f.acceptSample(t, WorkerRole, moment, at)
}

func TestLiveSampleRounds(t *testing.T) {
	f := newLiveFixture(t)
	f.acceptBoth(t)
	value := f.judge.Evidence()
	want := func(at time.Time, status LiveStatus) {
		t.Helper()
		if got := value.Status(at); got != status {
			t.Fatalf("sample status: got %+v, want %+v", got, status)
		}
	}
	want(f.start, LiveStatus{Reason: LivePending})
	for _, moment := range []LiveMoment{BeforeIntent, BeforeCommit} {
		asked := f.start.Add(time.Duration(moment) * time.Second)
		f.ask(t, moment, asked)
		want(asked, LiveStatus{Moment: moment, Reason: LivePending})
		f.acceptSample(t, WorkerRole, moment, asked)
		want(asked, LiveStatus{Moment: moment, Reason: LivePending})
		last := asked.Add(time.Nanosecond)
		f.acceptSample(t, ServerRole, moment, last)
		want(last, LiveStatus{Moment: moment, AsOf: last, Held: true})
		want(last.Add(time.Nanosecond), LiveStatus{Moment: moment, AsOf: last, Held: true})
	}
}

func TestLiveRoundChallengeSource(t *testing.T) {
	draw := bytes.Repeat([]byte{'i'}, 32)
	t.Run("short_successful_draw", func(t *testing.T) {
		f := newLiveFixture(t)
		f.acceptBoth(t)
		request, reason := f.judge.ask(BeforeIntent, f.start, func(dst []byte) (int, error) {
			return copy(dst, draw[:31]), nil
		})
		if request != (HoldRequest{}) || reason != LiveChallengeFailed || f.judge.Status(f.start).Reason != LiveChallengeFailed {
			t.Fatal("partial entropy draw issued a question or did not latch")
		}
	})
	for _, row := range []struct {
		name string
		next []byte
		want LiveReason
	}{
		{"short_draw", draw[:31], LiveChallengeFailed},
		{"repeated_draw", draw, LiveRepeatedChallenge},
		{"fresh_draw", append(bytes.Repeat([]byte{'c'}, 32), '!'), LiveOK},
	} {
		t.Run(row.name, func(t *testing.T) {
			random := bytes.NewReader(append(append(liveFixtureRandom(), draw...), row.next...))
			f := newLiveFixtureWithRandom(t, random)
			f.acceptBoth(t)
			f.completeRound(t, BeforeIntent, f.start)
			if f.rounds[BeforeIntent] != base64.RawURLEncoding.EncodeToString(draw) {
				t.Fatal("first question did not carry the first round draw")
			}
			request, got := f.judge.Ask(BeforeCommit, f.start)
			if got != row.want {
				t.Fatalf("second question: got %v, want %v", got, row.want)
			}
			if got == LiveOK {
				want := HoldRequest{Kind: RequestSample, Round: base64.RawURLEncoding.EncodeToString(row.next[:32])}
				if request != want || random.Len() != 1 {
					t.Fatal("second question did not carry exactly the next 32-byte draw")
				}
			} else if request != (HoldRequest{}) || f.judge.Status(f.start).Reason != row.want {
				t.Fatal("failed round draw issued a request or did not latch")
			}
		})
	}
	for i, role := range []string{ServerRole, WorkerRole} {
		t.Run("repeated_"+role+"_challenge", func(t *testing.T) {
			initial := liveFixtureRandom()
			random := bytes.NewReader(append(initial, initial[i*32:(i+1)*32]...))
			f := newLiveFixtureWithRandom(t, random)
			f.acceptBoth(t)
			if request, got := f.judge.Ask(BeforeIntent, f.start); got != LiveRepeatedChallenge || request != (HoldRequest{}) {
				t.Fatalf("first question repeating a disclosed challenge: got %v, want repeated challenge", got)
			}
		})
	}
}

func TestLiveSampleFreshness(t *testing.T) {
	for _, role := range []string{ServerRole, WorkerRole} {
		t.Run(role, func(t *testing.T) {
			for _, row := range []string{"unasked_sample", "prior_round_value"} {
				t.Run(row, func(t *testing.T) {
					f := newLiveFixture(t)
					f.acceptBoth(t)
					f.completeRound(t, BeforeIntent, f.start)
					early := f.sample(role, BeforeCommit)
					early.Round = AddressFingerprint("unasked")
					if row == "prior_round_value" {
						early.Round = f.rounds[BeforeIntent]
					}
					asked := f.start.Add(time.Millisecond)
					f.ask(t, BeforeCommit, asked)
					if got := f.judge.AcceptSample(role, early, asked); got != LiveWrongSession {
						t.Fatalf("sample made before the question: got %v, want wrong session", got)
					}
				})
			}
		})
	}
}

func TestLiveSampleOrder(t *testing.T) {
	for _, row := range []struct {
		name string
		run  func(*testing.T, *liveFixture) LiveReason
		want LiveReason
	}{
		{"no_answers", func(_ *testing.T, f *liveFixture) LiveReason {
			_, reason := f.judge.Ask(BeforeIntent, f.start)
			return reason
		}, LiveMissingAnswer},
		{"sample_before_question", func(t *testing.T, f *liveFixture) LiveReason {
			f.acceptBoth(t)
			return f.judge.AcceptSample(ServerRole, f.sample(ServerRole, BeforeIntent), f.start)
		}, LiveUnexpectedSample},
		{"commit_first", func(t *testing.T, f *liveFixture) LiveReason {
			f.acceptBoth(t)
			_, reason := f.judge.Ask(BeforeCommit, f.start)
			return reason
		}, LiveMomentOrder},
		{"intent_twice", func(t *testing.T, f *liveFixture) LiveReason {
			f.acceptBoth(t)
			f.completeRound(t, BeforeIntent, f.start)
			_, reason := f.judge.Ask(BeforeIntent, f.start)
			return reason
		}, LiveMomentOrder},
		{"commit_while_intent_pending", func(t *testing.T, f *liveFixture) LiveReason {
			f.acceptBoth(t)
			f.ask(t, BeforeIntent, f.start)
			f.acceptSample(t, ServerRole, BeforeIntent, f.start)
			_, reason := f.judge.Ask(BeforeCommit, f.start)
			return reason
		}, LiveMomentOrder},
		{"commit_twice", func(t *testing.T, f *liveFixture) LiveReason {
			f.acceptBoth(t)
			f.completeRound(t, BeforeIntent, f.start)
			f.completeRound(t, BeforeCommit, f.start)
			_, reason := f.judge.Ask(BeforeCommit, f.start)
			return reason
		}, LiveMomentOrder},
		{"third_moment", func(t *testing.T, f *liveFixture) LiveReason {
			f.acceptBoth(t)
			f.completeRound(t, BeforeIntent, f.start)
			f.completeRound(t, BeforeCommit, f.start)
			_, reason := f.judge.Ask(BeforeCommit+1, f.start)
			return reason
		}, LiveMomentOrder},
		{"duplicate_sample", func(t *testing.T, f *liveFixture) LiveReason {
			f.acceptBoth(t)
			f.ask(t, BeforeIntent, f.start)
			f.acceptSample(t, ServerRole, BeforeIntent, f.start)
			return f.judge.AcceptSample(ServerRole, f.sample(ServerRole, BeforeIntent), f.start)
		}, LiveDuplicateSample},
		{"unknown_channel", func(t *testing.T, f *liveFixture) LiveReason {
			f.acceptBoth(t)
			f.ask(t, BeforeIntent, f.start)
			return f.judge.AcceptSample("unknown", f.sample(ServerRole, BeforeIntent), f.start)
		}, LiveWrongRole},
		{"other_role", func(t *testing.T, f *liveFixture) LiveReason {
			f.acceptBoth(t)
			f.ask(t, BeforeIntent, f.start)
			return f.judge.AcceptSample(WorkerRole, f.sample(ServerRole, BeforeIntent), f.start)
		}, LiveWrongRole},
		{"replay_at_commit", func(t *testing.T, f *liveFixture) LiveReason {
			f.acceptBoth(t)
			f.completeRound(t, BeforeIntent, f.start)
			f.ask(t, BeforeCommit, f.start)
			return f.judge.AcceptSample(ServerRole, f.sample(ServerRole, BeforeIntent), f.start)
		}, LiveWrongSequence},
		{"explicit_loss", func(t *testing.T, f *liveFixture) LiveReason {
			f.acceptBoth(t)
			f.completeRound(t, BeforeIntent, f.start)
			return f.judge.Lose(f.start)
		}, LiveLostSample},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newLiveFixture(t)
			if got := row.run(t, f); got != row.want {
				t.Fatalf("order or loss: got %v, want %v", got, row.want)
			}
			if got := f.judge.AcceptSample(WorkerRole, f.sample(WorkerRole, BeforeIntent), f.start); got != row.want {
				t.Fatalf("sample after refusal: got %v, want latched %v", got, row.want)
			}
			if request, got := f.judge.Ask(BeforeIntent, f.start); request != (HoldRequest{}) || got != row.want {
				t.Fatalf("ask after refusal: got (%v, %v), want no request and %v", request, got, row.want)
			}
			if status := f.judge.Status(f.start); status.Held || status.Reason != row.want {
				t.Fatalf("status after refusal: %+v, want latched %v", status, row.want)
			}
		})
	}
}

func TestLiveSampleFields(t *testing.T) {
	for _, row := range []struct {
		name   string
		change func(*Sample)
	}{
		{"version", func(s *Sample) { s.Version++ }},
		{"binding", func(s *Sample) { s.Binding.Challenge += "changed" }},
		{"backend", func(s *Sample) { s.BackendPID++ }},
		{"postmaster", func(s *Sample) { s.PostmasterStart++ }},
		{"marker", func(s *Sample) { s.Marker += "A" }},
		{"database", func(s *Sample) { s.Database += "_other" }},
		{"login", func(s *Sample) { s.Role += "_other" }},
		{"session_login", func(s *Sample) { s.SessionRole += "_other" }},
		{"read_only", func(s *Sample) { s.ReadOnly = false }},
	} {
		for _, role := range []string{ServerRole, WorkerRole} {
			t.Run(role+"/"+row.name, func(t *testing.T) {
				f := newLiveFixture(t)
				f.acceptBoth(t)
				f.ask(t, BeforeIntent, f.start)
				sample := f.sample(role, BeforeIntent)
				row.change(&sample)
				if got := f.judge.AcceptSample(role, sample, f.start); got != LiveWrongSession {
					t.Fatalf("changed sample: got %v, want wrong session", got)
				}
				if got := f.judge.AcceptSample(role, f.sample(role, BeforeIntent), f.start); got != LiveWrongSession {
					t.Fatalf("correct sample after refusal: got %v, want wrong session", got)
				}
			})
		}
	}
}

func TestLiveSampleTime(t *testing.T) {
	for _, limit := range []string{"question", "sample", "hold"} {
		for _, edge := range []struct {
			name   string
			offset time.Duration
		}{
			{"one_ns_before", -time.Nanosecond}, {"at", 0}, {"one_ns_after", time.Nanosecond},
		} {
			t.Run(limit+"/"+edge.name, func(t *testing.T) {
				f := newLiveFixture(t)
				f.acceptBoth(t)
				asked := f.start
				var boundary time.Time
				want := LiveOK
				switch limit {
				case "question":
					boundary = asked
					if edge.offset < 0 {
						want = LiveTimeOrder
					}
				case "sample":
					boundary = asked.Add(f.plan.SampleLimit)
					if edge.offset >= 0 {
						want = LiveLateSample
					}
				case "hold":
					boundary = f.plan.HoldDeadline
					asked = boundary.Add(-time.Nanosecond)
					if edge.offset >= 0 {
						want = LiveHoldExpired
					}
				}
				f.ask(t, BeforeIntent, asked)
				at := boundary.Add(edge.offset)
				sample := f.sample(ServerRole, BeforeIntent)
				if got := f.judge.AcceptSample(ServerRole, sample, at); got != want {
					t.Fatalf("sample time: got %v, want %v", got, want)
				}
				if want != LiveOK && f.judge.Status(at).Reason != want {
					t.Fatal("sample timing refusal did not latch")
				}
			})
		}
	}
	t.Run("zero_time", func(t *testing.T) {
		f := newLiveFixture(t)
		if got := f.judge.AcceptAnswer(ServerRole, f.answers[ServerRole], time.Time{}); got != LiveTimeOrder {
			t.Fatalf("zero receipt time: got %v, want time-order refusal", got)
		}
	})
}

func TestLiveObservationTimeout(t *testing.T) {
	for _, row := range []struct {
		name string
		prep func(*testing.T, *liveFixture) time.Time
		want LiveReason
	}{
		{"missing_answer", func(_ *testing.T, f *liveFixture) time.Time { return f.plan.DeliveryDeadline }, LiveMissingAnswer},
		{"missing_sample", func(t *testing.T, f *liveFixture) time.Time {
			f.acceptBoth(t)
			f.ask(t, BeforeIntent, f.start)
			f.acceptSample(t, ServerRole, BeforeIntent, f.start)
			return f.start.Add(f.plan.SampleLimit)
		}, LiveLostSample},
		{"retained_hold", func(t *testing.T, f *liveFixture) time.Time {
			f.acceptBoth(t)
			f.completeRound(t, BeforeIntent, f.start)
			return f.plan.HoldDeadline
		}, LiveHoldExpired},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newLiveFixture(t)
			limit := row.prep(t, f)
			before := f.judge.Status(limit.Add(-time.Nanosecond))
			if before.Held != (row.want == LiveHoldExpired) || before.Reason != LiveOK && before.Reason != LivePending {
				t.Fatalf("status before timeout: %+v", before)
			}
			got := f.judge.Status(limit)
			if got.Held || got.Reason != row.want {
				t.Fatalf("status timeout: %+v, want refusal %v", got, row.want)
			}
			if after := f.judge.Status(limit.Add(time.Nanosecond)); after != got {
				t.Fatalf("status after timeout: %+v, want %+v", after, got)
			}
		})
	}
}

const liveEvidenceGolden = `{"version":1,"installation":"installation-1","operation":"update-1","generation":4,"candidate":"candidate-1","database":"private_db","marker":"update-ABCDEFGHIJKLMNOPQRSTUVWXYZ","default_account":"99d3d288-9be3-4d78-88ef-e8160d3aaf59","core":18,"sync":9,"postmaster_start":1730000000000000,"roles":[{"role":"server","image":"server-digest","instance":"server-instance","attempt":"attempt_abcdefghijklmnop","backend_pid":4321,"challenge_sha256":"yJxTPI2P1d0x-DlJ6O5UJ3lWAFaZ_3gRtIlOCFcBVPY"},{"role":"worker","image":"worker-digest","instance":"worker-instance","attempt":"attempt_bcdefghijklmnopq","backend_pid":4322,"challenge_sha256":"dE5WzklCSBzp9OCG-WxCA3dtoBZe3YHvNLcSbHWi-nc"}]}` + "\n"

func TestLiveEvidenceRoundTrip(t *testing.T) {
	f := newLiveFixture(t)
	var zero LiveEvidence
	if got := zero.Status(f.start); got.Held || got.Reason != LiveInvalidEvidence {
		t.Fatalf("zero evidence status: %+v", got)
	}
	f.acceptBoth(t)
	live := f.judge.Evidence()
	raw := live.Bytes()
	for _, role := range []string{ServerRole, WorkerRole} {
		a := f.answers[role]
		for _, private := range []string{a.Binding.Challenge, a.Proof.Peer.Address, a.Proof.Role} {
			if bytes.Contains(raw, []byte(private)) {
				t.Fatal("evidence contains a private binding member")
			}
		}
	}
	if string(raw) != liveEvidenceGolden {
		t.Fatal("event 16 text differs from the canonical golden")
	}
	history, reason := ReadLiveEvidence(raw)
	if reason != LiveOK || string(history.Bytes()) != liveEvidenceGolden {
		t.Fatalf("canonical readback failed: %v", reason)
	}
	raw[0] = '!'
	if string(live.Bytes()) != liveEvidenceGolden || string(history.Bytes()) != liveEvidenceGolden {
		t.Fatal("evidence value changed through returned bytes")
	}
	f.completeRound(t, BeforeIntent, f.start)
	f.completeRound(t, BeforeCommit, f.start)
	if string(live.Bytes()) != liveEvidenceGolden {
		t.Fatal("sample rounds changed the event 16 evidence")
	}
	if status := live.Status(f.start); !status.Held || status.Moment != BeforeCommit {
		t.Fatalf("live evidence lost its samples: %+v", status)
	}
	if status := history.Status(f.start); status != (LiveStatus{Reason: LiveHistorical}) {
		t.Fatalf("historical evidence obtained switch liveness: %+v", status)
	}
}

func TestLiveEvidenceChallengeCollision(t *testing.T) {
	for i, role := range []string{ServerRole, WorkerRole} {
		t.Run(role, func(t *testing.T) {
			random := liveFixtureRandom()
			plan, _ := liveFixturePlan()
			plan.Candidate.Identity = "candidate-" + base64.RawURLEncoding.EncodeToString(random[i*32:(i+1)*32])
			judge, reason := NewLiveJudge(plan, bytes.NewReader(random))
			if reason != LiveInvalidPlan || judge != nil {
				t.Fatalf("challenge in record data: got %v, want refusal", reason)
			}
		})
	}
}

func TestLiveEvidenceSize(t *testing.T) {
	for _, row := range []struct {
		name   string
		extras int
		want   LiveReason
	}{
		{"one_byte_below", -1, LiveOK}, {"at_limit", 0, LiveOK}, {"one_byte_above", 1, LiveInvalidEvidence},
	} {
		t.Run(row.name, func(t *testing.T) {
			raw := strings.Replace(liveEvidenceGolden, "candidate-1", "candidate-1"+strings.Repeat("i", (16<<10)-len(liveEvidenceGolden)+row.extras), 1)
			evidence, reason := ReadLiveEvidence([]byte(raw))
			if reason != row.want {
				t.Fatalf("evidence size: got %v, want %v", reason, row.want)
			}
			if reason == LiveOK && string(evidence.Bytes()) != raw {
				t.Fatal("bounded text changed on readback")
			}
		})
	}
}

func TestLiveEvidenceRefusals(t *testing.T) {
	const serverDigest = "yJxTPI2P1d0x-DlJ6O5UJ3lWAFaZ_3gRtIlOCFcBVPY"
	const workerDigest = "dE5WzklCSBzp9OCG-WxCA3dtoBZe3YHvNLcSbHWi-nc"
	header, roles, _ := strings.Cut(liveEvidenceGolden, `"roles":[`)
	server, worker, _ := strings.Cut(strings.TrimSuffix(roles, "]}\n"), "},{")
	swapped := header + `"roles":[{` + worker + "," + server + "}]}\n"
	for _, row := range []struct {
		name string
		raw  string
	}{
		{"empty", ""},
		{"unknown_field", strings.Replace(liveEvidenceGolden, `"version":1`, `"extra":1,"version":1`, 1)},
		{"unknown_role_field", strings.Replace(liveEvidenceGolden, `"backend_pid":4321`, `"extra":1,"backend_pid":4321`, 1)},
		{"duplicate_field", strings.Replace(liveEvidenceGolden, `"version":1`, `"version":1,"version":1`, 1)},
		{"case_variant", strings.Replace(liveEvidenceGolden, `"version"`, `"Version"`, 1)},
		{"wrong_key_order", strings.Replace(liveEvidenceGolden, `"core":18,"sync":9`, `"sync":9,"core":18`, 1)},
		{"wrong_role_order", swapped},
		{"unknown_role", strings.Replace(liveEvidenceGolden, `"role":"server"`, `"role":"other"`, 1)},
		{"missing_role", header + `"roles":[` + server + "}]}\n"},
		{"extra_role", strings.TrimSuffix(liveEvidenceGolden, "]}\n") + "," + server + "}]}\n"},
		{"second_document", liveEvidenceGolden + "{}\n"},
		{"whitespace", " " + liveEvidenceGolden},
		{"crlf", strings.ReplaceAll(liveEvidenceGolden, "\n", "\r\n")},
		{"no_lf", strings.TrimSuffix(liveEvidenceGolden, "\n")},
		{"escaped_text", strings.Replace(liveEvidenceGolden, "installation-1", `installation\u002d1`, 1)},
		{"wrong_version", strings.Replace(liveEvidenceGolden, `"version":1`, `"version":2`, 1)},
		{"operation_character", strings.Replace(liveEvidenceGolden, "update-1", "update:1", 1)},
		{"operation_length", strings.Replace(liveEvidenceGolden, "update-1", strings.Repeat("a", 129), 1)},
		{"low_generation", strings.Replace(liveEvidenceGolden, `"generation":4`, `"generation":1`, 1)},
		{"high_generation", strings.Replace(liveEvidenceGolden, `"generation":4`, `"generation":`+strconv.FormatUint(uint64(math.MaxInt)+1, 10), 1)},
		{"path", strings.Replace(liveEvidenceGolden, "candidate-1", "/candidate-1", 1)},
		{"repeated_instance", strings.Replace(liveEvidenceGolden, "worker-instance", "server-instance", 1)},
		{"repeated_attempt", strings.Replace(liveEvidenceGolden, "attempt_bcdefghijklmnopq", "attempt_abcdefghijklmnop", 1)},
		{"invalid_attempt", strings.Replace(liveEvidenceGolden, "attempt_bcdefghijklmnopq", "attempt_bcdefghijklmnop1", 1)},
		{"repeated_backend", strings.Replace(liveEvidenceGolden, "4322", "4321", 1)},
		{"zero_backend", strings.Replace(liveEvidenceGolden, `"backend_pid":4321`, `"backend_pid":0`, 1)},
		{"high_backend", strings.Replace(liveEvidenceGolden, `"backend_pid":4321`, `"backend_pid":2147483648`, 1)},
		{"repeated_digest", strings.Replace(liveEvidenceGolden, workerDigest, serverDigest, 1)},
		{"malformed_digest", strings.Replace(liveEvidenceGolden, serverDigest, serverDigest[:42]+"!", 1)},
		{"short_digest", strings.Replace(liveEvidenceGolden, serverDigest, serverDigest[:40], 1)},
		{"alternate_digest", strings.Replace(liveEvidenceGolden, serverDigest, serverDigest+"\\n", 1)},
		{"nonzero_padding_bits", strings.Replace(liveEvidenceGolden, serverDigest, serverDigest[:42]+"Z", 1)},
	} {
		t.Run(row.name, func(t *testing.T) {
			evidence, got := ReadLiveEvidence([]byte(row.raw))
			if got != LiveInvalidEvidence || evidence.Bytes() != nil {
				t.Fatalf("evidence refusal: got %v, want refusal and no evidence", got)
			}
		})
	}
}
