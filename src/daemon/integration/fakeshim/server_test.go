package main

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"google.golang.org/protobuf/proto"

	conversationv1 "zettel/proto/conversation/v1"
	shimv1 "zettel/proto/shim/v1"

	"connectrpc.com/connect"
)

// TestRememberPushedBashKeysACreatedAnnouncementsStart covers the WatchBash
// opening frame's source: a `created`-origin announcement states the shell's
// original start, which is what the stream must open with.
func TestRememberPushedBashKeysACreatedAnnouncementsStart(t *testing.T) {
	// Arrange
	srv := newServer(NewRecorder(), Profile{}, nil)
	bash := &conversationv1.AgentBash{Result: &conversationv1.AgentBash_Start{Start: &conversationv1.AgentBashStart{
		Command: &conversationv1.AgentBashCommand{Line: "sleep 5"},
	}}}

	// Act
	srv.rememberPushedBash(&conversationv1.AgentFrame{
		Result: &conversationv1.AgentFrame_DetachedWork{DetachedWork: &conversationv1.AgentDetachedWork{
			Work: &conversationv1.DetachedWorkId{Value: "work-1"},
			Origin: &conversationv1.AgentDetachedWork_Created{Created: &conversationv1.DetachedWorkCreated{
				WorkCreated: &conversationv1.DetachableWork{Work: &conversationv1.DetachableWork_Bash{Bash: bash}},
			}},
		}},
	})

	// Assert
	if got := srv.bashStart("work-1").GetStart().GetCommand().GetLine(); got != "sleep 5" {
		t.Fatalf("WatchBash would open with command %q, want the announced sleep 5", got)
	}
}

// TestRememberPushedBashAliasesADetachedUnitsStart covers the other origin: a
// `detached` announcement names only the in-turn unit, whose own start frame
// carried the command.
func TestRememberPushedBashAliasesADetachedUnitsStart(t *testing.T) {
	// Arrange
	srv := newServer(NewRecorder(), Profile{}, nil)
	srv.rememberPushedBash(&conversationv1.AgentFrame{
		Result: &conversationv1.AgentFrame_Update{Update: &conversationv1.AgentUpdate{
			Update: &conversationv1.AgentUpdate_Activity{Activity: &conversationv1.AgentActivity{
				ActivityId: &conversationv1.AgentActivityId{Value: "unit-1"},
				Item: &conversationv1.AgentActivity_Bash{Bash: &conversationv1.AgentBash{
					Result: &conversationv1.AgentBash_Start{Start: &conversationv1.AgentBashStart{
						Command: &conversationv1.AgentBashCommand{Line: "make test"},
					}},
				}},
			}},
		}},
	})

	// Act
	srv.rememberPushedBash(&conversationv1.AgentFrame{
		Result: &conversationv1.AgentFrame_DetachedWork{DetachedWork: &conversationv1.AgentDetachedWork{
			Work: &conversationv1.DetachedWorkId{Value: "work-2"},
			Origin: &conversationv1.AgentDetachedWork_Detached{Detached: &conversationv1.DetachedWorkDetached{
				DetachedFromId: &conversationv1.AgentActivityId{Value: "unit-1"},
			}},
		}},
	})

	// Assert
	if got := srv.bashStart("work-2").GetStart().GetCommand().GetLine(); got != "make test" {
		t.Fatalf("WatchBash would open with command %q, want the detached unit's make test", got)
	}
}

// TestBashStartFallsBackToABareStart covers a work handle the script never
// described: the stream still opens, because the daemon's client takes the
// first frame as the open's answer.
func TestBashStartFallsBackToABareStart(t *testing.T) {
	// Arrange
	srv := newServer(NewRecorder(), Profile{}, nil)

	// Act
	got := srv.bashStart("unknown")

	// Assert
	if got.GetStart() == nil {
		t.Fatalf("bashStart = %v, want a start arm", got)
	}
}

// openAsk is the pushed frame that opens one permission ask.
func openAsk(id, gated string) *conversationv1.AgentFrame {
	return &conversationv1.AgentFrame{
		AgentId: &conversationv1.AgentId{Value: MainAgentID},
		Result: &conversationv1.AgentFrame_Update{Update: &conversationv1.AgentUpdate{
			Update: &conversationv1.AgentUpdate_Permission{Permission: &conversationv1.AgentPermission{
				Id:        &conversationv1.AgentPermissionId{Value: id},
				GatedCall: &conversationv1.AgentActivityId{Value: gated},
				Result: &conversationv1.AgentPermission_Start{
					Start: &conversationv1.AgentPermissionStart{}},
			}},
		}},
	}
}

// TestSettlePermissionPublishesADenialsSettleFrame covers the decision the
// daemon draws the answered card from: the fake must put the ask's own settle
// frame on the agent's stream, as the real shim does.
func TestSettlePermissionPublishesADenialsSettleFrame(t *testing.T) {
	// Arrange
	srv := newServer(NewRecorder(), Profile{}, nil)
	srv.rememberPushedPermission(MainAgentID, openAsk("perm-1", "act-1"))
	_, stream := srv.agents.subscribe()

	// Act
	if !srv.settlePermission(&conversationv1.AgentPermissionDecision{
		Ask:      &conversationv1.AgentPermissionId{Value: "perm-1"},
		Decision: &conversationv1.AgentPermissionDecision_Denied{Denied: &conversationv1.AgentPermissionDeniedByUser{Message: proto.String("no")}},
	}) {
		t.Fatal("settlePermission = false, want the remembered ask settled")
	}

	// Assert
	frame := (<-stream).frame.GetUpdate().GetPermission()
	if frame.GetSuccess().GetDenied().GetUser().GetMessage() != "no" {
		t.Fatalf("settle frame = %v, want a user denial carrying the reason", frame)
	}
	if frame.GetGatedCall().GetValue() != "act-1" {
		t.Fatalf("settle frame gated_call = %v, want the ask's own", frame.GetGatedCall())
	}
}

// TestSettlePermissionRefusesAnAskItWasNeverToldAbout is the other edge: an
// unknown ask settles nothing rather than inventing a frame.
func TestSettlePermissionRefusesAnAskItWasNeverToldAbout(t *testing.T) {
	// Arrange
	srv := newServer(NewRecorder(), Profile{}, nil)

	// Act
	settled := srv.settlePermission(&conversationv1.AgentPermissionDecision{
		Ask:      &conversationv1.AgentPermissionId{Value: "perm-nope"},
		Decision: &conversationv1.AgentPermissionDecision_Denied{Denied: &conversationv1.AgentPermissionDeniedByUser{}},
	})

	// Assert
	if settled {
		t.Fatal("settlePermission = true for an ask the fake never opened, want false")
	}
}

// TestPushedFrameRendersTheAgentFrameArm covers the ordinary push: an agent
// frame becomes the agent_frame arm of the history entry WatchAgent delivers.
func TestPushedFrameRendersTheAgentFrameArm(t *testing.T) {
	// Arrange.
	pushed := agentFrame{agent: MainAgentID, frame: &conversationv1.AgentFrame{
		AgentId: &conversationv1.AgentId{Value: MainAgentID},
	}}

	// Act.
	entry := pushed.entry()

	// Assert.
	if entry.GetAgentFrame() == nil {
		t.Fatalf("entry = %T, want the agent_frame arm", entry.GetEntry())
	}
}

// TestPushedUserPromptRendersTheUserPromptArm covers the arm a prompt's own
// content blocks reach the daemon on: a pushed prompt must NOT be wrapped as
// an agent frame, or the feed never draws a prompt row for it.
func TestPushedUserPromptRendersTheUserPromptArm(t *testing.T) {
	// Arrange.
	pushed := agentFrame{agent: MainAgentID, prompt: &conversationv1.AgentPrompt{
		Id: &conversationv1.TurnId{Value: "turn-1"},
	}}

	// Act.
	entry := pushed.entry()

	// Assert.
	if entry.GetUserPrompt().GetId().GetValue() != "turn-1" {
		t.Fatalf("entry = %T, want the user_prompt arm carrying turn-1", entry.GetEntry())
	}
}

func TestStampedEntryCarriesEveryStampOfThePush(t *testing.T) {
	tests := []struct {
		name string
		cmd  Command
		want agentFrame
	}{
		{name: "an unstamped push leaves the pointer to the book and states no turn or place",
			cmd: Command{Op: OpPushUserPrompt}, want: agentFrame{agent: MainAgentID}},
		{name: "a stamped prompt or frame carries its pointer, turn and place",
			cmd:  Command{Op: OpPushUserPrompt, Pointer: "g-1", Turn: "turn-1", PlaceMs: 1_800_000_000_000},
			want: agentFrame{agent: MainAgentID, pointer: "g-1", turn: "turn-1", placeMs: 1_800_000_000_000}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act.
			got := stampedEntry(tt.cmd, MainAgentID)

			// Assert.
			if got.agent != tt.want.agent || got.pointer != tt.want.pointer || got.turn != tt.want.turn || got.placeMs != tt.want.placeMs {
				t.Fatalf("stampedEntry = %+v, want %+v", got, tt.want)
			}
		})
	}
}

// TestHibernateFailureProfileRefusesEveryCall covers the profile's standing
// transport failure: it is in force from the fake's birth and does not run
// out, which is what a test scripting a drain sweep's repeated attempts needs.
func TestHibernateFailureProfileRefusesEveryCall(t *testing.T) {
	// Arrange
	srv := newServer(NewRecorder(), Profile{HibernateFailure: "transport blew up"}, nil)
	req := connect.NewRequest(&shimv1.HibernateRequest{})

	// Act
	_, first := srv.Hibernate(context.Background(), req)
	_, second := srv.Hibernate(context.Background(), req)

	// Assert
	if first == nil || second == nil {
		t.Fatalf("Hibernate errors = (%v, %v), want the profile's failure on every call", first, second)
	}
}

// TestHibernateTurnInFlightProfileAnswersTheTypedRefusal covers the other
// profile arm: the shim's own turn_in_flight refusal rather than a transport
// failure.
func TestHibernateTurnInFlightProfileAnswersTheTypedRefusal(t *testing.T) {
	// Arrange
	srv := newServer(NewRecorder(), Profile{HibernateTurnInFlight: true}, nil)

	// Act
	resp, err := srv.Hibernate(context.Background(), connect.NewRequest(&shimv1.HibernateRequest{}))

	// Assert
	if err != nil {
		t.Fatalf("Hibernate = error %v, want the typed refusal", err)
	}
	if resp.Msg.GetError().GetTurnInFlight() == nil {
		t.Fatalf("Hibernate = %v, want a turn_in_flight refusal", resp.Msg)
	}
}

// TestAScriptedHibernateAnswerWinsOverTheProfile covers the precedence: a
// scripted answer is the narrower instruction and is taken first.
func TestAScriptedHibernateAnswerWinsOverTheProfile(t *testing.T) {
	// Arrange
	srv := newServer(NewRecorder(), Profile{HibernateTurnInFlight: true}, nil)
	srv.queueAnswer(RPCHibernate, &shimv1.HibernateResponse{
		Result: &shimv1.HibernateResponse_Success{Success: &shimv1.HibernateSuccess{}},
	}, "")

	// Act
	resp, err := srv.Hibernate(context.Background(), connect.NewRequest(&shimv1.HibernateRequest{}))

	// Assert
	if err != nil || resp.Msg.GetSuccess() == nil {
		t.Fatalf("Hibernate = (%v, %v), want the scripted success", resp.Msg, err)
	}
}

// TestTheReannouncementStatesTheTurnInFlightNow covers the re-announcement's
// turn_in_flight: it is the shim's LIVE answer, as the real shim's
// reannounceStart gives it, never the value StartSession answered with.
func TestTheReannouncementStatesTheTurnInFlightNow(t *testing.T) {
	turn := &conversationv1.TurnId{Value: "turn-1"}
	tests := []struct {
		name string
		// act drives the fake after its session has started.
		act  func(srv *server)
		want string
	}{
		{
			name: "a started turn is in flight",
			act:  func(srv *server) { srv.openTurn(turn) },
			want: "turn-1",
		},
		{
			name: "the main agent's success ends it",
			act: func(srv *server) {
				srv.openTurn(turn)
				srv.settleTurn(MainAgentID, "", &conversationv1.AgentFrame{Result: &conversationv1.AgentFrame_Success{Success: &conversationv1.AgentSuccess{}}})
			},
			want: "",
		},
		{
			name: "the main agent's failure ends it",
			act: func(srv *server) {
				srv.openTurn(turn)
				srv.settleTurn(MainAgentID, "", &conversationv1.AgentFrame{Result: &conversationv1.AgentFrame_Failure{Failure: &conversationv1.AgentFailure{}}})
			},
			want: "",
		},
		{
			name: "a subagent's terminal leaves it standing",
			act: func(srv *server) {
				srv.openTurn(turn)
				srv.settleTurn("sub-1", "", &conversationv1.AgentFrame{Result: &conversationv1.AgentFrame_Success{Success: &conversationv1.AgentSuccess{}}})
			},
			want: "turn-1",
		},
		{
			name: "a main-agent frame that is no terminal leaves it standing",
			act: func(srv *server) {
				srv.openTurn(turn)
				srv.settleTurn(MainAgentID, "", &conversationv1.AgentFrame{Result: &conversationv1.AgentFrame_Update{Update: &conversationv1.AgentUpdate{}}})
			},
			want: "turn-1",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			srv := newServer(NewRecorder(), Profile{}, nil)
			srv.noteVendorSession(&shimv1.StartSessionResponse{Result: &shimv1.StartSessionResponse_Success{Success: &shimv1.StartSessionSuccess{
				Session: &conversationv1.SessionStarted{VendorSessionId: "vendor-1"},
			}}})

			// Act
			tt.act(srv)

			// Assert
			got := srv.startedSession()
			if got.GetVendorSessionId() != "vendor-1" {
				t.Fatalf("re-announced vendor session = %q, want the started vendor-1", got.GetVendorSessionId())
			}
			if got.GetTurnInFlight().GetValue() != tt.want {
				t.Fatalf("re-announced turn_in_flight = %q, want %q", got.GetTurnInFlight().GetValue(), tt.want)
			}
		})
	}
}

// TestTheReannouncementStatesTheTurnWaitingBehindTheAdoptedTurn covers the
// adopted turn the fake models as the real shim does: a VENDOR_STARTED prompt
// to the main agent opens a turn that runs AHEAD of a started one, so the
// re-announcement names it in flight and the started turn as waiting.
func TestTheReannouncementStatesTheTurnWaitingBehindTheAdoptedTurn(t *testing.T) {
	started := &conversationv1.TurnId{Value: "turn-1"}
	vendor := &conversationv1.AgentPrompt{
		Id:     &conversationv1.TurnId{Value: "turn-v"},
		Origin: conversationv1.PromptOrigin_PROMPT_ORIGIN_VENDOR_STARTED,
	}
	success := &conversationv1.AgentFrame{Result: &conversationv1.AgentFrame_Success{Success: &conversationv1.AgentSuccess{}}}
	tests := []struct {
		name         string
		act          func(srv *server)
		wantInFlight string
		wantWaiting  []string
	}{
		{
			name:         "a vendor-started turn runs ahead of the started one",
			act:          func(srv *server) { srv.openTurn(started); srv.adoptTurn(MainAgentID, vendor) },
			wantInFlight: "turn-v",
			wantWaiting:  []string{"turn-1"},
		},
		{
			name:         "a vendor-started turn alone waits for nothing",
			act:          func(srv *server) { srv.adoptTurn(MainAgentID, vendor) },
			wantInFlight: "turn-v",
		},
		{
			name: "the vendor-started turn's own terminal leaves the started one running",
			act: func(srv *server) {
				srv.openTurn(started)
				srv.adoptTurn(MainAgentID, vendor)
				srv.settleTurn(MainAgentID, "turn-v", success)
			},
			wantInFlight: "turn-1",
		},
		{
			name: "an unstamped terminal ends the running vendor-started turn",
			act: func(srv *server) {
				srv.openTurn(started)
				srv.adoptTurn(MainAgentID, vendor)
				srv.settleTurn(MainAgentID, "", success)
			},
			wantInFlight: "turn-1",
		},
		{
			name: "the waiting turn's own terminal leaves the vendor-started one running",
			act: func(srv *server) {
				srv.openTurn(started)
				srv.adoptTurn(MainAgentID, vendor)
				srv.settleTurn(MainAgentID, "turn-1", success)
			},
			wantInFlight: "turn-v",
		},
		{
			name: "a prompt of another origin adopts nothing",
			act: func(srv *server) {
				srv.openTurn(started)
				srv.adoptTurn(MainAgentID, &conversationv1.AgentPrompt{
					Id:     &conversationv1.TurnId{Value: "turn-u"},
					Origin: conversationv1.PromptOrigin_PROMPT_ORIGIN_WEBAPP_USER_SENT,
				})
			},
			wantInFlight: "turn-1",
		},
		{
			name:         "a subagent's vendor-started prompt adopts nothing",
			act:          func(srv *server) { srv.openTurn(started); srv.adoptTurn("sub-1", vendor) },
			wantInFlight: "turn-1",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			srv := newServer(NewRecorder(), Profile{}, nil)
			srv.noteVendorSession(&shimv1.StartSessionResponse{Result: &shimv1.StartSessionResponse_Success{Success: &shimv1.StartSessionSuccess{
				Session: &conversationv1.SessionStarted{VendorSessionId: "vendor-1"},
			}}})

			// Act
			tt.act(srv)

			// Assert
			got := srv.startedSession()
			var waiting []string
			for _, turn := range got.GetTurnsWaiting() {
				waiting = append(waiting, turn.GetValue())
			}
			if got.GetTurnInFlight().GetValue() != tt.wantInFlight || !slices.Equal(waiting, tt.wantWaiting) {
				t.Fatalf("re-announced (turn_in_flight, turns_waiting) = (%q, %v), want (%q, %v)",
					got.GetTurnInFlight().GetValue(), waiting, tt.wantInFlight, tt.wantWaiting)
			}
			var adopted, wantAdopted []string
			for _, turn := range got.GetAdoptedTurns() {
				adopted = append(adopted, turn.GetTurn().GetValue()+"|"+turn.GetOrigin().String())
			}
			if tt.wantInFlight == "turn-v" {
				wantAdopted = []string{"turn-v|PROMPT_ORIGIN_VENDOR_STARTED"}
			}
			if !slices.Equal(adopted, wantAdopted) {
				t.Fatalf("re-announced adopted_turns = %v, want %v", adopted, wantAdopted)
			}
		})
	}
}

// TestTheReannouncementLeavesTheAnsweredSessionUntouched covers the clone: the
// re-announcement's live turn is stated on a copy, so the SessionStarted
// StartSession answered with is never rewritten under a reader of it.
func TestTheReannouncementLeavesTheAnsweredSessionUntouched(t *testing.T) {
	// Arrange
	srv := newServer(NewRecorder(), Profile{}, nil)
	answered := &conversationv1.SessionStarted{VendorSessionId: "vendor-1"}
	srv.noteVendorSession(&shimv1.StartSessionResponse{Result: &shimv1.StartSessionResponse_Success{Success: &shimv1.StartSessionSuccess{Session: answered}}})
	srv.openTurn(&conversationv1.TurnId{Value: "turn-1"})

	// Act
	srv.startedSession()

	// Assert
	if answered.GetTurnInFlight() != nil {
		t.Fatalf("the answered SessionStarted's turn_in_flight = %v, want it untouched", answered.GetTurnInFlight())
	}
}

// TestTheReannouncementIsNothingBeforeASessionStarted covers the one state
// with nothing to re-state.
func TestTheReannouncementIsNothingBeforeASessionStarted(t *testing.T) {
	// Arrange
	srv := newServer(NewRecorder(), Profile{}, nil)
	srv.openTurn(&conversationv1.TurnId{Value: "turn-1"})

	// Act
	got := srv.startedSession()

	// Assert
	if got != nil {
		t.Fatalf("re-announcement before StartSession = %v, want none", got)
	}
}

// TestAKilledTurnIsNoLongerReannouncedInFlight covers the kill's own terminal:
// the fake ends a killed turn on the stream, so no later watch re-announces it
// as still running.
func TestAKilledTurnIsNoLongerReannouncedInFlight(t *testing.T) {
	// Arrange
	srv := newServer(NewRecorder(), Profile{}, nil)
	srv.noteVendorSession(&shimv1.StartSessionResponse{Result: &shimv1.StartSessionResponse_Success{Success: &shimv1.StartSessionSuccess{
		Session: &conversationv1.SessionStarted{VendorSessionId: "vendor-1"},
	}}})
	srv.openTurn(&conversationv1.TurnId{Value: "turn-1"})

	// Act
	if _, err := srv.KillTurn(context.Background(), connect.NewRequest(&shimv1.KillTurnRequest{})); err != nil {
		t.Fatalf("KillTurn = %v, want the kill accepted", err)
	}

	// Assert
	if got := srv.startedSession().GetTurnInFlight(); got != nil {
		t.Fatalf("re-announced turn_in_flight after the kill = %v, want none", got)
	}
}

// TestAQueryDeathLeavesNothingLive covers what a dead vendor query leaves: no
// turn and no live work, so an unforced KillSession has nothing to refuse over.
func TestAQueryDeathLeavesNothingLive(t *testing.T) {
	tests := []struct {
		name     string
		update   *conversationv1.SessionUpdate
		wantLive bool
	}{
		{name: "the query died", update: &conversationv1.SessionUpdate{Update: &conversationv1.SessionUpdate_QueryDied{QueryDied: &conversationv1.SessionQueryDied{}}}},
		{name: "another session update", update: &conversationv1.SessionUpdate{Update: &conversationv1.SessionUpdate_Diagnostics{Diagnostics: &conversationv1.SessionDiagnostics{}}}, wantLive: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			srv := newServer(NewRecorder(), Profile{}, nil)
			srv.noteVendorSession(&shimv1.StartSessionResponse{Result: &shimv1.StartSessionResponse_Success{Success: &shimv1.StartSessionSuccess{
				Session: &conversationv1.SessionStarted{VendorSessionId: "vendor-1", LiveWork: []*conversationv1.AgentDetachedWork{{}}},
			}}})
			srv.openTurn(&conversationv1.TurnId{Value: "turn-1"})

			// Act
			srv.noteQueryDeath(tt.update)

			// Assert
			if live := srv.liveState(); (live != nil) != tt.wantLive {
				t.Fatalf("live state = %v, want live %v", live, tt.wantLive)
			}
		})
	}
}

// TestTheReannouncementStatesTheLiveWorkSetLast covers set_live_work: once a
// membership is stated, every later re-announcement carries it, as the real
// shim's reannounceStart recomputes what is live now.
func TestTheReannouncementStatesTheLiveWorkSetLast(t *testing.T) {
	// Arrange
	srv := newServer(NewRecorder(), Profile{}, nil)
	shell := &conversationv1.AgentDetachedWork{Work: &conversationv1.DetachedWorkId{Value: "w-1"}}
	srv.noteVendorSession(&shimv1.StartSessionResponse{Result: &shimv1.StartSessionResponse_Success{Success: &shimv1.StartSessionSuccess{
		Session: &conversationv1.SessionStarted{VendorSessionId: "vendor-1", LiveWork: []*conversationv1.AgentDetachedWork{shell}},
	}}})

	// Act
	srv.setLiveWork(nil)

	// Assert
	if got := srv.startedSession().GetLiveWork(); len(got) != 0 {
		t.Fatalf("re-announced live_work = %v, want the empty membership last stated", got)
	}
}

// TestTheReannouncementStatesTheAnsweredLiveWorkUntilOneIsSet covers the
// default: with no membership stated, the re-announcement carries what
// StartSession answered with.
func TestTheReannouncementStatesTheAnsweredLiveWorkUntilOneIsSet(t *testing.T) {
	// Arrange
	srv := newServer(NewRecorder(), Profile{}, nil)
	shell := &conversationv1.AgentDetachedWork{Work: &conversationv1.DetachedWorkId{Value: "w-1"}}

	// Act
	srv.noteVendorSession(&shimv1.StartSessionResponse{Result: &shimv1.StartSessionResponse_Success{Success: &shimv1.StartSessionSuccess{
		Session: &conversationv1.SessionStarted{VendorSessionId: "vendor-1", LiveWork: []*conversationv1.AgentDetachedWork{shell}},
	}}})

	// Assert
	if got := srv.startedSession().GetLiveWork(); len(got) != 1 || got[0].GetWork().GetValue() != "w-1" {
		t.Fatalf("re-announced live_work = %v, want the answered w-1", got)
	}
}

// TestTheFakeModelsAJoinAsTheRealShimDoes covers join_running_turn in the
// fake: a join while a turn runs leaves that turn in flight, takes its place
// when it ends, and a folded prompt row ends the join.
func TestTheFakeModelsAJoinAsTheRealShimDoes(t *testing.T) {
	started := &conversationv1.TurnId{Value: "turn-1"}
	join := &shimv1.StartTurnRequest{Turn: &conversationv1.TurnId{Value: "turn-2"}, JoinRunningTurn: true}
	success := &conversationv1.AgentFrame{Result: &conversationv1.AgentFrame_Success{Success: &conversationv1.AgentSuccess{}}}
	folded := &conversationv1.AgentPrompt{Id: join.GetTurn(), FoldedInto: started}
	tests := []struct {
		name         string
		act          func(srv *server)
		wantInFlight string
	}{
		{name: "a join leaves the running turn in flight", act: func(srv *server) {
			srv.openTurn(started)
			srv.joinTurn(join)
		}, wantInFlight: "turn-1"},
		{name: "the running turn's end stands the join in its place", act: func(srv *server) {
			srv.openTurn(started)
			srv.joinTurn(join)
			srv.settleTurn(MainAgentID, "turn-1", success)
		}, wantInFlight: "turn-2"},
		{name: "a folded join leaves nothing once the running turn ends", act: func(srv *server) {
			srv.openTurn(started)
			srv.joinTurn(join)
			srv.foldTurn(MainAgentID, folded)
			srv.settleTurn(MainAgentID, "turn-1", success)
		}, wantInFlight: ""},
		{name: "the oldest of two joins takes the running turn's place", act: func(srv *server) {
			srv.openTurn(started)
			srv.joinTurn(join)
			srv.joinTurn(&shimv1.StartTurnRequest{Turn: &conversationv1.TurnId{Value: "turn-3"}, JoinRunningTurn: true})
			srv.settleTurn(MainAgentID, "turn-1", success)
		}, wantInFlight: "turn-2"},
		{name: "the join behind the oldest takes its place once it ends", act: func(srv *server) {
			srv.openTurn(started)
			srv.joinTurn(join)
			srv.joinTurn(&shimv1.StartTurnRequest{Turn: &conversationv1.TurnId{Value: "turn-3"}, JoinRunningTurn: true})
			srv.settleTurn(MainAgentID, "turn-1", success)
			srv.settleTurn(MainAgentID, "turn-2", success)
		}, wantInFlight: "turn-3"},
		{name: "a join with nothing running joins nothing", act: func(srv *server) {
			if srv.joinTurn(join) {
				srv.openTurn(started)
			}
		}, wantInFlight: ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			srv := newServer(NewRecorder(), Profile{}, nil)
			srv.noteVendorSession(&shimv1.StartSessionResponse{Result: &shimv1.StartSessionResponse_Success{Success: &shimv1.StartSessionSuccess{
				Session: &conversationv1.SessionStarted{VendorSessionId: "vendor-1"},
			}}})

			// Act
			tt.act(srv)

			// Assert
			if got := srv.startedSession().GetTurnInFlight().GetValue(); got != tt.wantInFlight {
				t.Fatalf("turn in flight = %q, want %q", got, tt.wantInFlight)
			}
		})
	}
}

// TestTheFakeRefusesAJoinWithNoTurnToJoin covers StartTurn's
// no_turn_to_join arm as the real shim answers it: a join with no turn
// running is refused and opens nothing, while a join beside a turn the vendor
// started and an ordinary start with nothing running are taken.
func TestTheFakeRefusesAJoinWithNoTurnToJoin(t *testing.T) {
	join := &shimv1.StartTurnRequest{Turn: &conversationv1.TurnId{Value: "turn-2"}, JoinRunningTurn: true}
	tests := []struct {
		name         string
		arrange      func(srv *server)
		req          *shimv1.StartTurnRequest
		wantRefused  bool
		wantInFlight string
	}{
		{name: "a join with nothing running is refused and opens nothing", arrange: func(*server) {}, req: join, wantRefused: true, wantInFlight: ""},
		{name: "a join beside a vendor-started turn is taken", arrange: func(srv *server) {
			srv.adoptTurn(MainAgentID, &conversationv1.AgentPrompt{
				Id:     &conversationv1.TurnId{Value: "adopted-1"},
				Origin: conversationv1.PromptOrigin_PROMPT_ORIGIN_VENDOR_STARTED,
			})
		}, req: join, wantRefused: false, wantInFlight: "adopted-1"},
		{name: "an ordinary start with nothing running opens its turn", arrange: func(*server) {}, req: &shimv1.StartTurnRequest{Turn: &conversationv1.TurnId{Value: "turn-2"}}, wantRefused: false, wantInFlight: "turn-2"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			srv := newServer(NewRecorder(), Profile{}, nil)
			srv.noteVendorSession(&shimv1.StartSessionResponse{Result: &shimv1.StartSessionResponse_Success{Success: &shimv1.StartSessionSuccess{
				Session: &conversationv1.SessionStarted{VendorSessionId: "vendor-1"},
			}}})
			tt.arrange(srv)

			// Act
			resp, err := srv.StartTurn(context.Background(), connect.NewRequest(tt.req))

			// Assert
			if err != nil {
				t.Fatalf("StartTurn = error %v, want an answer", err)
			}
			if refused := resp.Msg.GetFailure().GetNoTurnToJoin() != nil; refused != tt.wantRefused {
				t.Fatalf("StartTurn = %v, want refused as no_turn_to_join: %v", resp.Msg, tt.wantRefused)
			}
			if got := srv.startedSession().GetTurnInFlight().GetValue(); got != tt.wantInFlight {
				t.Fatalf("turn in flight = %q, want %q", got, tt.wantInFlight)
			}
		})
	}
}

func TestAppendTranscriptLine(t *testing.T) {
	cases := []struct {
		name      string
		configDir bool
		lines     []string
		want      string
	}{
		{name: "creates the file and its directory", configDir: true, lines: []string{`{"a":1}`}, want: "{\"a\":1}\n"},
		{name: "appends to an existing transcript", configDir: true, lines: []string{`{"a":1}`, `{"b":2}`}, want: "{\"a\":1}\n{\"b\":2}\n"},
		{name: "writes nothing without a config dir", configDir: false, lines: []string{`{"a":1}`}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			configDir := t.TempDir()
			if tc.configDir {
				t.Setenv("CLAUDE_CONFIG_DIR", configDir)
			} else {
				t.Setenv("CLAUDE_CONFIG_DIR", "")
			}
			t.Chdir(t.TempDir())

			// Act
			for _, line := range tc.lines {
				if err := appendTranscriptLine("v-1", line); err != nil {
					t.Fatalf("appendTranscriptLine: %v", err)
				}
			}

			// Assert
			if !tc.configDir {
				entries, err := os.ReadDir(configDir)
				if err != nil || len(entries) != 0 {
					t.Fatalf("config dir holds %v (err %v), want nothing", entries, err)
				}
				return
			}
			got, err := os.ReadFile(transcriptPath("v-1"))
			if err != nil {
				t.Fatalf("read the transcript: %v", err)
			}
			if string(got) != tc.want {
				t.Errorf("transcript = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestAppendTranscriptLineSurfacesAnUnwritableDirectory(t *testing.T) {
	// Arrange
	configDir := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", configDir)
	t.Chdir(t.TempDir())
	if err := os.WriteFile(filepath.Join(configDir, "projects"), nil, 0o644); err != nil {
		t.Fatal(err)
	}

	// Act
	err := appendTranscriptLine("v-1", `{"a":1}`)

	// Assert
	if err == nil {
		t.Fatal("appendTranscriptLine wrote under a file posing as the projects directory")
	}
}

// TestAwaitSubscriberAnswersOnceAWatchSubscribes pins the latch a test waits
// on before pushing to a tail-only watch.
func TestAwaitSubscriberAnswersOnceAWatchSubscribes(t *testing.T) {
	// Arrange
	h := newHub[agentFrame]()
	answered := make(chan error, 1)
	go func() { answered <- h.awaitSubscriber(context.Background()) }()

	// Act
	h.subscribe()

	// Assert
	if err := <-answered; err != nil {
		t.Fatalf("awaitSubscriber = %v, want nil once a watch subscribed", err)
	}
}

func TestAwaitSubscriberAnswersAtOnceWhenAWatchIsAlreadySubscribed(t *testing.T) {
	// Arrange
	h := newHub[agentFrame]()
	h.subscribe()

	// Act
	err := h.awaitSubscriber(context.Background())

	// Assert
	if err != nil {
		t.Fatalf("awaitSubscriber = %v, want nil", err)
	}
}

func TestAwaitSubscriberEndsWithItsContext(t *testing.T) {
	// Arrange
	h := newHub[agentFrame]()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	// Act
	err := h.awaitSubscriber(ctx)

	// Assert
	if err != context.Canceled {
		t.Fatalf("awaitSubscriber = %v, want context.Canceled", err)
	}
}

func TestSetSessionRemoteControlAnswers(t *testing.T) {
	reattach := "bridge-earlier"
	tests := []struct {
		name        string
		req         *shimv1.SetSessionRemoteControlRequest
		wantEnabled bool
		wantBridge  string
	}{
		{"an on with nothing to re-bind gets the fake's own bridge", &shimv1.SetSessionRemoteControlRequest{Enabled: true, Name: "main (doom)"}, true, FakeBridgeSessionID},
		{"an on re-binds the bridge it names", &shimv1.SetSessionRemoteControlRequest{Enabled: true, Name: "main (doom)", ReattachBridgeSessionId: &reattach}, true, reattach},
		{"an off answers no bridge", &shimv1.SetSessionRemoteControlRequest{}, false, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			srv := newServer(NewRecorder(), Profile{}, nil)

			// Act
			resp, err := srv.SetSessionRemoteControl(context.Background(), connect.NewRequest(tt.req))

			// Assert
			success := resp.Msg.GetSuccess()
			if err != nil || success == nil || success.GetEnabled() != tt.wantEnabled || success.GetBridgeSessionId() != tt.wantBridge {
				t.Fatalf("SetSessionRemoteControl = (%v, %v), want enabled %v bridge %q", resp.Msg, err, tt.wantEnabled, tt.wantBridge)
			}
		})
	}
}

func TestSetSessionRemoteControlIsRecorded(t *testing.T) {
	// Arrange
	rec := NewRecorder()
	srv := newServer(rec, Profile{}, nil)

	// Act
	if _, err := srv.SetSessionRemoteControl(context.Background(), connect.NewRequest(&shimv1.SetSessionRemoteControlRequest{})); err != nil {
		t.Fatalf("SetSessionRemoteControl: %v", err)
	}

	// Assert
	if got := rec.Count(RPCSetSessionRemoteControl); got != 1 {
		t.Fatalf("recorded %d SetSessionRemoteControl calls, want 1", got)
	}
}

func TestAScriptedRemoteControlRefusalIsAnswered(t *testing.T) {
	// Arrange
	srv := newServer(NewRecorder(), Profile{}, nil)
	srv.queueAnswer(RPCSetSessionRemoteControl, &shimv1.SetSessionRemoteControlResponse{
		Result: &shimv1.SetSessionRemoteControlResponse_Failure{Failure: &shimv1.SetSessionRemoteControlFailure{
			Cause:  &shimv1.SetSessionRemoteControlFailure_VendorRefused{VendorRefused: &shimv1.SetSessionRemoteControlVendorRefused{}},
			Detail: "remote control is disabled by policy",
		}},
	}, "")

	// Act
	resp, err := srv.SetSessionRemoteControl(context.Background(), connect.NewRequest(&shimv1.SetSessionRemoteControlRequest{Enabled: true, Name: "main (doom)"}))

	// Assert
	if err != nil || resp.Msg.GetFailure().GetVendorRefused() == nil {
		t.Fatalf("SetSessionRemoteControl = (%v, %v), want the scripted vendor refusal", resp.Msg, err)
	}
}

func TestTheFakeHoldsTheBridgeItWasLastToldOf(t *testing.T) {
	reattach := "bridge-earlier"
	on := &shimv1.SetSessionRemoteControlRequest{Enabled: true, Name: "main (doom)", ReattachBridgeSessionId: &reattach}
	tests := []struct {
		name string
		asks []*shimv1.SetSessionRemoteControlRequest
		want string
	}{
		{"an on holds the bridge", []*shimv1.SetSessionRemoteControlRequest{on}, reattach},
		{"an off holds none", []*shimv1.SetSessionRemoteControlRequest{on, {}}, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			srv := newServer(NewRecorder(), Profile{}, nil)

			// Act
			for _, ask := range tt.asks {
				if _, err := srv.SetSessionRemoteControl(context.Background(), connect.NewRequest(ask)); err != nil {
					t.Fatalf("SetSessionRemoteControl: %v", err)
				}
			}

			// Assert
			if got := srv.heldBridge(); got != tt.want {
				t.Fatalf("held bridge = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestAnAgentStreamServesItsOwnBookAlone(t *testing.T) {
	cases := []struct {
		name   string
		agent  string
		target string
		want   bool
	}{
		{name: "a subagent's frame on its own stream", agent: "sub-1", target: "sub-1", want: true},
		{name: "a subagent's frame on the main stream", agent: "sub-1", target: "", want: false},
		{name: "a subagent's frame on another subagent's stream", agent: "sub-1", target: "sub-2", want: false},
		{name: "the main agent's frame on the main stream", agent: MainAgentID, target: "", want: true},
		{name: "a frame naming no agent on the main stream", agent: "", target: "", want: true},
		{name: "a frame naming no agent on a subagent's stream", agent: "", target: "sub-1", want: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			f := agentFrame{agent: tc.agent}

			// Act
			got := f.servedTo(tc.target)

			// Assert
			if got != tc.want {
				t.Fatalf("a frame of %q served to a stream of %q = %v, want %v", tc.agent, tc.target, got, tc.want)
			}
		})
	}
}
