package server

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"

	"zettel/daemon/internal/deployapi"
	"zettel/daemon/internal/state/mergestate"
	"zettel/daemon/internal/state/workspacestate"
	"zettel/daemon/internal/workspaceapi"
	frontendv1 "zettel/proto/frontend/v1"
	workspacev1 "zettel/proto/workspace/v1"
	zettelv1 "zettel/proto/zettel/v1"

	"zettel/daemon/internal/ids"
)

// standingOf is an ownership whose standing differs by workspace: one absent
// from it is this daemon's.
type standingOf map[ids.WorkspaceID]workspaceapi.Standing

func (o standingOf) Standing(_ context.Context, ws ids.WorkspaceID) (workspaceapi.Standing, error) {
	if standing, named := o[ws]; named {
		return standing, nil
	}
	return workspaceapi.StandingOwned, nil
}

func (o standingOf) AwaitAdopted(ctx context.Context, ws ids.WorkspaceID) (workspaceapi.Standing, error) {
	return o.Standing(ctx, ws)
}

func (o standingOf) Created(ids.WorkspaceID) {}

func (o standingOf) ServingClaimed(context.Context, ids.WorkspaceID) {}

// probedID is the workspace a probe request names at the path under test.
const probedID = "ws-probed"

// workspacePaths answers every place MSG's type can name a workspace, each a
// chain of fields, through nested, repeated and oneof messages. A message
// already on the chain is not entered again.
func workspacePaths(md protoreflect.MessageDescriptor) [][]protoreflect.FieldDescriptor {
	refName := (&workspacev1.WorkspaceRef{}).ProtoReflect().Descriptor().FullName()
	var out [][]protoreflect.FieldDescriptor
	var walk func(protoreflect.MessageDescriptor, []protoreflect.FieldDescriptor, map[protoreflect.FullName]bool)
	walk = func(md protoreflect.MessageDescriptor, chain []protoreflect.FieldDescriptor, on map[protoreflect.FullName]bool) {
		on[md.FullName()] = true
		defer delete(on, md.FullName())
		for i := range md.Fields().Len() {
			field := md.Fields().Get(i)
			target := field.Message()
			if field.IsMap() {
				target = field.MapValue().Message()
			}
			if target == nil {
				continue
			}
			here := append(append([]protoreflect.FieldDescriptor{}, chain...), field)
			if target.FullName() == refName {
				out = append(out, here)
				continue
			}
			if !on[target.FullName()] {
				walk(target, here, on)
			}
		}
	}
	walk(md, nil, map[protoreflect.FullName]bool{})
	return out
}

// pathName spells PATH as REQUEST.field.field.
func pathName(md protoreflect.MessageDescriptor, path []protoreflect.FieldDescriptor) string {
	names := []string{strings.TrimSuffix(string(md.Name()), "Request")}
	for _, field := range path {
		names = append(names, string(field.Name()))
	}
	return strings.Join(names, ".")
}

// probeRequest answers a request of MT naming probedID at PATH, beside another
// workspace at its own top-level `workspace` when PATH is not that field, so a
// path that only stands in for an absent `workspace` is not taken as routed.
func probeRequest(mt protoreflect.MessageType, path []protoreflect.FieldDescriptor) proto.Message {
	msg := mt.New()
	refName := (&workspacev1.WorkspaceRef{}).ProtoReflect().Descriptor().FullName()
	if top := mt.Descriptor().Fields().ByName("workspace"); top != nil && top != path[0] &&
		top.Message() != nil && top.Message().FullName() == refName {
		msg.Set(top, protoreflect.ValueOfMessage((&workspacev1.WorkspaceRef{Id: "ws-top"}).ProtoReflect()))
	}
	at := msg
	for i, field := range path {
		last := i == len(path)-1
		switch {
		case field.IsMap():
			panic("a request names a workspace in a map: teach probeRequest to fill one")
		case field.IsList():
			list := at.Mutable(field).List()
			element := list.AppendMutable().Message()
			at = element
		default:
			at = at.Mutable(field).Message()
		}
		if last {
			at.Set(at.Descriptor().Fields().ByName("id"), protoreflect.ValueOfString(probedID))
		}
	}
	return msg.Interface()
}

// routedOnPath reports whether a call naming a workspace at PATH is sent to the
// daemon serving it.
func routedOnPath(msg proto.Message) bool {
	if opensPage(msg) || announcesMove(msg) || arrangesSidebar(msg) {
		return false
	}
	if _, named := requestInstance(msg); named {
		return false
	}
	return servedWorkspaceID(msg) == probedID
}

// The rules a workspace a call is NOT routed on is handled by.
const (
	// readFromRegistry is a workspace whose record alone is read, whichever
	// daemon serves it (resolveRegistered).
	readFromRegistry = "its record is read from the registry"
	// arrangedHere is a place in the sidebar's order (arrangesSidebar).
	arrangedHere = "the sidebar is arranged on the daemon that draws it"
	// carriedPerWorkspace is a call over many workspaces (OpenTabs,
	// PromptWorkspaces), which carries each one's part to the daemon serving it.
	carriedPerWorkspace = "each workspace's part is carried to its serving daemon"
	// toANamedDaemon is a call that names the daemon it goes to.
	toANamedDaemon = "the call names its daemon"
	// heldHere is a call the accepting daemon answers whatever serves the
	// workspace.
	heldHere = "the accepting daemon answers it"
	// forkedHere is the workspace a create forks. The create is not routed on
	// it: a daemon handing over makes no workspace (creategate), so only the
	// daemon that accepts creates can make the fork.
	//
	// THE FORK POINT IS NOT YET ASKED OF THE DAEMON SERVING THE FORKED ONE: a
	// turn that daemon runs is unknown here, and the fork carries it.
	forkedHere = "the daemon that makes the workspace makes its fork"
	// neededHere is a workspace the call acts on beside another. No one daemon
	// is sure to serve both, so the call is refused, with nothing written,
	// until the one asked does (resolveRef).
	neededHere = "the daemon asked must serve it"
)

// unroutedWorkspaces is the rule of every place a request names a workspace it
// is not routed on.
//
// A NEW ENTRY IS A CLAIM ABOUT THE HANDLER AND ALL IT CALLS: a readFromRegistry
// workspace is resolved with resolveRegistered (or one of its forms) and
// v.record, never with resolveRef or v.owned, which refuse it for as long as
// another daemon serves it, and nothing below the handler acts on it. No test
// here reads that far: the ones below stop at the handler. A call that needs
// the daemon serving the workspace is routed on it instead (servedWorkspaceID).
var unroutedWorkspaces = map[string]string{
	"ArrangeSidebar.create_agent_subsection.created_by": arrangedHere,
	"ArrangeSidebar.create_agent_subsection.workspaces": arrangedHere,
	"ArrangeSidebar.move_child.before":                  arrangedHere,
	"ArrangeSidebar.move_child.workspace":               arrangedHere,
	"ArrangeSidebar.move_repository_block.parent":       arrangedHere,
	"ArrangeSidebar.move_subsection.before_workspace":   arrangedHere,
	"ArrangeSidebar.place_workspace.before":             arrangedHere,
	"ArrangeSidebar.place_workspace.workspace":          arrangedHere,
	"ArrangeSidebar.place_workspaces.before":            arrangedHere,
	"ArrangeSidebar.place_workspaces.workspaces":        arrangedHere,
	"MoveWorkspace.target":                              arrangedHere,
	"MoveWorkspace.workspace":                           arrangedHere,
	"SwapWorkspaces.target":                             arrangedHere,
	"SwapWorkspaces.workspace":                          arrangedHere,

	"OpenTabs.workspaces.workspace": carriedPerWorkspace,
	"PromptWorkspaces.recipients":   carriedPerWorkspace,

	"AcceptHandedWorkspace.workspace":    heldHere,
	"AwaitIdle.workspaces":               heldHere,
	"WatchPage.workspace_page.workspace": heldHere,
	"WatchWorkspaceMentions.viewer":      heldHere,

	"CreateWorkspace.context_origin.fork.workspace": forkedHere,

	"ChangeWorkspaceLinks.set.ownership.owned.follow.following.subscription.subscriber": readFromRegistry,
	"CompactWorkspace.requester.workspace.workspace":                                    readFromRegistry,
	"CreateWorkspace.one_shot.close_after.workspace":                                    readFromRegistry,
	"CreateWorkspace.one_shot.context.workspace":                                        readFromRegistry,
	"CreateWorkspace.one_shot.landing_target.workspace.workspace":                       readFromRegistry,
	"CreateWorkspace.one_shot.relationship.child.parent":                                readFromRegistry,
	"CreateWorkspace.requester.workspace.workspace":                                     readFromRegistry,
	"CreateWorkspace.standard.landing_target.workspace.workspace":                       readFromRegistry,
	"CreateWorkspace.standard.relationship.child.parent":                                readFromRegistry,
	"DiscardMerge.requester.workspace.workspace":                                        readFromRegistry,
	"FindWorkspaces.caller":                                                             readFromRegistry,
	"FindWorkspaces.created_by":                                                         readFromRegistry,
	"FindWorkspaces.login.of_workspace":                                                 readFromRegistry,
	"FindWorkspaces.parent":                                                             readFromRegistry,
	"FinishWorkspace.requester.workspace.workspace":                                     readFromRegistry,
	"GatherWorkspaces.caller":                                                           readFromRegistry,
	"ListGithubMergeQueueSubscriptions.subscriber":                                      readFromRegistry,
	"ListGithubWorkflowRunSubscriptions.subscriber":                                     readFromRegistry,
	"ListPullRequestSubscriptions.subscriber":                                           readFromRegistry,
	"ListSlackThreadSubscriptions.subscriber":                                           readFromRegistry,
	"LocateWorkspace.named.repository_of":                                               readFromRegistry,
	"PassColdGate.requester.workspace":                                                  readFromRegistry,
	"PostToSlackThread.poster":                                                          readFromRegistry,
	"PromptWorkspaces.sender":                                                           readFromRegistry,
	"ReadSlackThread.reader":                                                            readFromRegistry,
	"RecordDirectLanding.caller":                                                        readFromRegistry,
	"ReportDesktopBannerClicked.click.workspace":                                        readFromRegistry,
	"ReportLatencies.latencies.workspace":                                               readFromRegistry,
	"ReportLatencies.page_stalls.workspace":                                             readFromRegistry,
	"ReportRecencyReach.reaches.workspace":                                              readFromRegistry,
	"RequeueMerge.requester.workspace.workspace":                                        readFromRegistry,
	"RunTests.requester.workspace.workspace":                                            readFromRegistry,
	"SelectInEditor.followed_from":                                                      readFromRegistry,
	"SelectWorkspace.rollback.unshown":                                                  readFromRegistry,
	"SetSlackThreadMode.subscriber":                                                     readFromRegistry,
	"SetWorkspaceCorrespondence.awaiting.awaited":                                       readFromRegistry,
	"SetWorkspaceCorrespondence.requester.workspace.workspace":                          readFromRegistry,
	"SetWorkspaceModel.requester.workspace.workspace":                                   readFromRegistry,
	"SetWorkspaceOneShot.requester.workspace.workspace":                                 readFromRegistry,
	"SetWorkspaceParent.child_of.parent":                                                readFromRegistry,
	"SetWorkspaceParent.landing_target.workspace.workspace":                             readFromRegistry,
	"SetWorkspaceParent.requester.workspace.workspace":                                  readFromRegistry,
	"SubmitPrompt.sent_by":                                                              readFromRegistry,
	"SubscribeGithubMergeQueue.subscriber":                                              readFromRegistry,
	"SubscribeGithubWorkflowRun.subscriber":                                             readFromRegistry,
	"SubscribeMergeQueue.subscriber":                                                    readFromRegistry,
	"SubscribePullRequest.subscriber":                                                   readFromRegistry,
	"SubscribeSlackThread.subscriber":                                                   readFromRegistry,
	"SubscribeWorkspace.followed":                                                       readFromRegistry,
	"SubscribeWorkspace.subscriber":                                                     readFromRegistry,
	"UnsubscribeGithubMergeQueue.subscriber":                                            readFromRegistry,
	"UnsubscribeGithubWorkflowRun.subscriber":                                           readFromRegistry,
	"UnsubscribeMergeQueue.subscriber":                                                  readFromRegistry,
	"UnsubscribePullRequest.subscriber":                                                 readFromRegistry,
	"UnsubscribeSlackThread.subscriber":                                                 readFromRegistry,
	"UnsubscribeWorkspace.followed":                                                     readFromRegistry,
	"UnsubscribeWorkspace.subscriber":                                                   readFromRegistry,
	"UpdateMergeQueue.move_to.ahead_of":                                                 readFromRegistry,
	"UpdateMergeQueue.move_to.behind":                                                   readFromRegistry,
	"UpdateMergeQueue.requester.workspace.workspace":                                    readFromRegistry,
	"UpdatePersistentWifiMode.asked_from":                                               readFromRegistry,
	"UpdateProductionCheck.fold.folded":                                                 neededHere,
	"UpdateProductionCheck.fold.surviving":                                              neededHere,
	"UpdateProductionCheck.lead":                                                        readFromRegistry,
	"UpdateSidebarView.fold_section.space":                                              readFromRegistry,
	"UpdateTestGovernor.requester.workspace.workspace":                                  readFromRegistry,
	"WithdrawWorkspaceFinish.requester.workspace.workspace":                             readFromRegistry,

	"SubscribePage.chat.thread":               toANamedDaemon,
	"SubscribePage.footer.workspace":          toANamedDaemon,
	"SubscribePage.login_terminal.workspace":  toANamedDaemon,
	"SubscribePage.topbar.workspace":          toANamedDaemon,
	"SubscribePage.web_workspace.workspace":   toANamedDaemon,
	"SubscribePage.workspace_mentions.viewer": toANamedDaemon,
}

// TestEveryWorkspaceACallNamesHasARule pins that no request can name a
// workspace with nothing said of which daemon answers for it. During the
// handover of 2026-12-23 OpenTabs named its workspaces in a list the routing
// did not read: the newer daemon refused each one the older still served, and
// the editor asked again without end.
func TestEveryWorkspaceACallNamesHasARule(t *testing.T) {
	// Arrange
	unknown := []string{}
	stale := map[string]bool{}
	for name := range unroutedWorkspaces {
		stale[name] = true
	}

	// Act
	service := zettelv1.File_zettel_v1_service_proto.Services().ByName("Zettel")
	for i := range service.Methods().Len() {
		input := service.Methods().Get(i).Input()
		mt, err := protoregistry.GlobalTypes.FindMessageByName(input.FullName())
		if err != nil {
			t.Fatalf("%s: %v", input.FullName(), err)
		}
		for _, path := range workspacePaths(input) {
			name := pathName(input, path)
			_, declared := unroutedWorkspaces[name]
			routed := routedOnPath(probeRequest(mt, path))
			switch {
			case routed && !declared:
			case !routed && declared:
				delete(stale, name)
			case !routed:
				unknown = append(unknown, name)
			}
		}
	}

	// Assert
	if len(unknown) != 0 {
		t.Errorf("requests name a workspace no rule covers; route the call on it (servedWorkspaceID), or resolve it from the registry and declare it in unroutedWorkspaces:\n%s", strings.Join(unknown, "\n"))
	}
	for name := range stale {
		t.Errorf("unroutedWorkspaces declares %s, which no request names or which the call is now routed on", name)
	}
}

// elsewhere is an unmarked caller's daemon beside the one that serves ws-2,
// which it refuses to be asked about: a call sent there fails.
func elsewhere(t *testing.T) (*harness, *workspacev1.WorkspaceRef) {
	t.Helper()
	h, other := arrangeHarness(t)
	there := brokenDaemon(t, func(w http.ResponseWriter) { w.WriteHeader(http.StatusInternalServerError) })
	deps := &h.Server.(*server).deps
	deps.Ownership = standingOf{"ws-2": workspaceapi.StandingNotYetAdopted}
	h.Rollout.standings = map[ids.WorkspaceID]deployapi.Standing{"ws-2": deployapi.StandingNotYetAdopted}
	deps.ServingElsewhere = func(_ context.Context, ws ids.WorkspaceID) (string, bool, error) {
		return there, ws == "ws-2", nil
	}
	return h, other
}

// succeeded reports whether MSG's result is its success arm.
func succeeded(msg proto.Message) bool {
	m := msg.ProtoReflect()
	field := m.Descriptor().Fields().ByName("success")
	return field != nil && m.Has(field)
}

// TestACallNamingAWorkspaceAnotherDaemonServesIsAnsweredHere pins the handlers
// behind the rules unroutedWorkspaces declares for the calls that refused such
// a workspace: each one answers, whatever the daemon serving it says. A followed
// link is told to that one, which here fails, and its click is answered the same.
func TestACallNamingAWorkspaceAnotherDaemonServesIsAnsweredHere(t *testing.T) {
	ctx := context.Background()
	arrange := func(change func(other *workspacev1.WorkspaceRef) *zettelv1.ArrangeSidebarRequest) func(*harness, *workspacev1.WorkspaceRef) (proto.Message, error) {
		return func(h *harness, other *workspacev1.WorkspaceRef) (proto.Message, error) {
			return answered(h.Unmarked.ArrangeSidebar(ctx, connect.NewRequest(change(other))))
		}
	}
	moveTo := func(to *zettelv1.UpdateMergeQueueMoveTo) *connect.Request[zettelv1.UpdateMergeQueueRequest] {
		return connect.NewRequest(&zettelv1.UpdateMergeQueueRequest{Requester: userRequester(), Action: &zettelv1.UpdateMergeQueueRequest_MoveTo{MoveTo: to}})
	}
	cases := []struct {
		name string
		call func(h *harness, other *workspacev1.WorkspaceRef) (proto.Message, error)
	}{
		{name: "a swap of it", call: func(h *harness, other *workspacev1.WorkspaceRef) (proto.Message, error) {
			return answered(h.Unmarked.SwapWorkspaces(ctx, connect.NewRequest(&zettelv1.SwapWorkspacesRequest{Workspace: other, Target: ref()})))
		}},
		{name: "a swap with it", call: func(h *harness, other *workspacev1.WorkspaceRef) (proto.Message, error) {
			return answered(h.Unmarked.SwapWorkspaces(ctx, connect.NewRequest(&zettelv1.SwapWorkspacesRequest{Workspace: ref(), Target: other})))
		}},
		{name: "a move of it", call: func(h *harness, other *workspacev1.WorkspaceRef) (proto.Message, error) {
			return answered(h.Unmarked.MoveWorkspace(ctx, connect.NewRequest(&zettelv1.MoveWorkspaceRequest{Workspace: other, Target: ref()})))
		}},
		{name: "a move beside it", call: func(h *harness, other *workspacev1.WorkspaceRef) (proto.Message, error) {
			return answered(h.Unmarked.MoveWorkspace(ctx, connect.NewRequest(&zettelv1.MoveWorkspaceRequest{Workspace: ref(), Target: other})))
		}},
		{name: "a subsection moved before it", call: arrange(func(other *workspacev1.WorkspaceRef) *zettelv1.ArrangeSidebarRequest {
			return &zettelv1.ArrangeSidebarRequest{Change: &zettelv1.ArrangeSidebarRequest_MoveSubsection{MoveSubsection: &zettelv1.ArrangeMoveSubsection{
				Subsection: subRef("sub-1"), To: &zettelv1.ArrangeMoveSubsection_BeforeWorkspace{BeforeWorkspace: other}}}}
		})},
		{name: "its placement", call: arrange(func(other *workspacev1.WorkspaceRef) *zettelv1.ArrangeSidebarRequest {
			return placeWorkspace(other, "", nil)
		})},
		{name: "a placement before it", call: arrange(func(other *workspacev1.WorkspaceRef) *zettelv1.ArrangeSidebarRequest {
			return placeWorkspace(ref(), "", other)
		})},
		{name: "a bulk placement of it", call: arrange(func(other *workspacev1.WorkspaceRef) *zettelv1.ArrangeSidebarRequest {
			return bulk([]*workspacev1.WorkspaceRef{ref(), other}, nil)
		})},
		{name: "a bulk placement before it", call: arrange(func(other *workspacev1.WorkspaceRef) *zettelv1.ArrangeSidebarRequest {
			return bulk([]*workspacev1.WorkspaceRef{ref()}, other)
		})},
		{name: "a subsection its agent creates", call: arrange(func(other *workspacev1.WorkspaceRef) *zettelv1.ArrangeSidebarRequest {
			return createAgentSubsection(other, "auth", ref())
		})},
		{name: "a subsection created with it", call: arrange(func(other *workspacev1.WorkspaceRef) *zettelv1.ArrangeSidebarRequest {
			return createAgentSubsection(ref(), "auth", other)
		})},
		{name: "its repository block's move", call: arrange(func(other *workspacev1.WorkspaceRef) *zettelv1.ArrangeSidebarRequest {
			return moveRepositoryBlock(other, "repo-2", nil)
		})},
		{name: "a child's move of it", call: arrange(func(other *workspacev1.WorkspaceRef) *zettelv1.ArrangeSidebarRequest {
			return moveChild(other, ref())
		})},
		{name: "a child's move before it", call: arrange(func(other *workspacev1.WorkspaceRef) *zettelv1.ArrangeSidebarRequest {
			return moveChild(ref(), other)
		})},
		{name: "a merge moved ahead of its own", call: func(h *harness, other *workspacev1.WorkspaceRef) (proto.Message, error) {
			return answered(h.Unmarked.UpdateMergeQueue(ctx, moveTo(&zettelv1.UpdateMergeQueueMoveTo{Workspace: ref(), Place: &zettelv1.UpdateMergeQueueMoveTo_AheadOf{AheadOf: other}})))
		}},
		{name: "a merge moved behind its own", call: func(h *harness, other *workspacev1.WorkspaceRef) (proto.Message, error) {
			return answered(h.Unmarked.UpdateMergeQueue(ctx, moveTo(&zettelv1.UpdateMergeQueueMoveTo{Workspace: ref(), Place: &zettelv1.UpdateMergeQueueMoveTo_Behind{Behind: other}})))
		}},
		{name: "its subscription to the merge queue", call: func(h *harness, other *workspacev1.WorkspaceRef) (proto.Message, error) {
			return answered(h.Unmarked.SubscribeMergeQueue(ctx, connect.NewRequest(&zettelv1.SubscribeMergeQueueRequest{Subscriber: other})))
		}},
		{name: "the end of its subscription to the merge queue", call: func(h *harness, other *workspacev1.WorkspaceRef) (proto.Message, error) {
			return answered(h.Unmarked.UnsubscribeMergeQueue(ctx, connect.NewRequest(&zettelv1.UnsubscribeMergeQueueRequest{Subscriber: other})))
		}},
		{name: "a direct landing it reports", call: func(h *harness, other *workspacev1.WorkspaceRef) (proto.Message, error) {
			h.Merge.directPath = mergestate.LandingQueueBypass
			return answered(h.Unmarked.RecordDirectLanding(ctx, connect.NewRequest(&zettelv1.RecordDirectLandingRequest{
				Repository: &workspacev1.RepositoryRef{Dir: "/repo"}, Branch: "feature", LandedHead: "abc", Caller: other})))
		}},
		{name: "a production check it leads", call: func(h *harness, other *workspacev1.WorkspaceRef) (proto.Message, error) {
			h.Merge.productionMade = []workspacestate.Workspace{{ID: "child-1", Dir: "/w/child-1"}}
			req := productionDispatch()
			req.Lead = other
			return answered(h.Unmarked.UpdateProductionCheck(ctx, connect.NewRequest(req)))
		}},
		{name: "a one-shot created about it", call: func(h *harness, other *workspacev1.WorkspaceRef) (proto.Message, error) {
			h.Verbs.createRec = workspacestate.Workspace{ID: "ws-created", Dir: "/tmp/ws", Name: "minted"}
			return answered(h.Unmarked.CreateWorkspace(ctx, connect.NewRequest(oneShotCreate(registeredRepoRef(h), other))))
		}},
		{name: "a link followed in its page", call: func(h *harness, other *workspacev1.WorkspaceRef) (proto.Message, error) {
			w := holdEditor(h)
			resp, err := answered(h.Unmarked.SelectInEditor(ctx, connect.NewRequest(&zettelv1.SelectInEditorRequest{Workspace: ref(), FollowedFrom: other})))
			if err == nil && succeeded(resp) {
				nextAddressed(w).sent()
			}
			return resp, err
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			h, other := elsewhere(t)

			// Act
			resp, err := tc.call(h, other)

			// Assert
			if err != nil || !succeeded(resp) {
				t.Fatalf("(%v) answered %v, want success from the daemon asked", err, resp)
			}
		})
	}
}

// TestAFoldOfARemediationAnotherDaemonServesWritesNothing pins that a fold is
// refused before its write, whichever side another daemon serves: past it, the
// sites have moved and the folded child can be neither closed nor folded again.
func TestAFoldOfARemediationAnotherDaemonServesWritesNothing(t *testing.T) {
	sides := []struct {
		name string
		fold func(other *workspacev1.WorkspaceRef) *zettelv1.UpdateProductionCheckRequest
	}{
		{name: "the folded one", fold: func(other *workspacev1.WorkspaceRef) *zettelv1.UpdateProductionCheckRequest {
			return foldOf(other, ref())
		}},
		{name: "the surviving one", fold: func(other *workspacev1.WorkspaceRef) *zettelv1.UpdateProductionCheckRequest {
			return foldOf(ref(), other)
		}},
	}
	standings := []struct {
		name     string
		standing workspaceapi.Standing
		arm      func(*zettelv1.UpdateProductionCheckError) bool
	}{
		{name: "not taken over yet", standing: workspaceapi.StandingNotYetAdopted,
			arm: func(e *zettelv1.UpdateProductionCheckError) bool { return e.GetNotYetAdopted() != nil }},
		{name: "handed on", standing: workspaceapi.StandingTransferringAway,
			arm: func(e *zettelv1.UpdateProductionCheckError) bool { return e.GetTransferringAway() != nil }},
	}
	for _, side := range sides {
		for _, tc := range standings {
			t.Run(side.name+"/"+tc.name, func(t *testing.T) {
				// Arrange
				h, other := elsewhere(t)
				h.Server.(*server).deps.Ownership = standingOf{"ws-2": tc.standing}

				// Act
				resp, err := h.Unmarked.UpdateProductionCheck(context.Background(), connect.NewRequest(side.fold(other)))

				// Assert
				if err != nil || !tc.arm(resp.Msg.GetError()) {
					t.Fatalf("UpdateProductionCheck = (%v, %v), want the handover's own arm", resp, err)
				}
				if len(h.Merge.folds) != 0 {
					t.Fatalf("folds = %v, want none", h.Merge.folds)
				}
			})
		}
	}
}

// answered is a unary answer's message.
func answered[T any, M interface {
	*T
	proto.Message
}](resp *connect.Response[T], err error) (proto.Message, error) {
	if err != nil {
		return nil, err
	}
	return M(resp.Msg), nil
}

// foldOf folds the remediation FOLDED into SURVIVING, led by the test
// workspace.
func foldOf(folded, surviving *workspacev1.WorkspaceRef) *zettelv1.UpdateProductionCheckRequest {
	return &zettelv1.UpdateProductionCheckRequest{Lead: ref(), Action: &zettelv1.UpdateProductionCheckRequest_Fold{
		Fold: &zettelv1.ProductionCheckFold{Folded: folded, Surviving: surviving}}}
}

// TestServedWorkspaceIDAnswersTheWorkspaceWhoseDaemonACallNeeds pins the calls
// whose subject is not their top-level workspace.
func TestServedWorkspaceIDAnswersTheWorkspaceWhoseDaemonACallNeeds(t *testing.T) {
	viewer := &workspacev1.WorkspaceRef{Id: "ws-viewer"}
	cases := []struct {
		name string
		msg  proto.Message
		want string
	}{
		{name: "a chat call's thread", msg: &zettelv1.SwitchChatSiblingRequest{Thread: &workspacev1.WorkspaceRef{Id: "ws-thread"}}, want: "ws-thread"},
		{name: "a page's own feed, unnamed", msg: &zettelv1.OpenFeedRequest{Workspace: viewer}, want: "ws-viewer"},
		{name: "a page's own feed, named", msg: &zettelv1.OpenFeedRequest{Workspace: viewer, Feed: feedAddressFor("ws-viewer")}, want: "ws-viewer"},
		{name: "a child's feed", msg: &zettelv1.OpenFeedRequest{Workspace: viewer, Feed: feedAddressFor("ws-child")}, want: "ws-child"},
		{name: "a feed that does not decode", msg: &zettelv1.OpenFeedRequest{Workspace: viewer, Feed: &frontendv1.FeedId{Value: "not-a-feed-id"}}, want: "ws-viewer"},
		{name: "a page of a child's feed", msg: &zettelv1.GetFeedPageRequest{Workspace: viewer, Feed: feedAddressFor("ws-child")}, want: "ws-child"},
		{name: "any other call's workspace", msg: &zettelv1.GetWorkspaceStatusRequest{Workspace: viewer}, want: "ws-viewer"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Act and assert
			if got := servedWorkspaceID(tc.msg); got != tc.want {
				t.Fatalf("servedWorkspaceID = %q, want %q", got, tc.want)
			}
		})
	}
}

// TestAFeedIsServedByItsOwnersDaemonWhicheverServesThePage pins both feed calls
// as the daemon serving the feed's owner receives them, marked forwarded.
func TestAFeedIsServedByItsOwnersDaemonWhicheverServesThePage(t *testing.T) {
	ctx := context.Background()
	calls := []struct {
		name string
		call func(h *harness, feed *frontendv1.FeedId) (proto.Message, error)
	}{
		{name: "opening", call: func(h *harness, feed *frontendv1.FeedId) (proto.Message, error) {
			return answered(h.Client.OpenFeed(ctx, connect.NewRequest(&zettelv1.OpenFeedRequest{Workspace: ref(), Feed: feed})))
		}},
		{name: "a page of it", call: func(h *harness, feed *frontendv1.FeedId) (proto.Message, error) {
			return answered(h.Client.GetFeedPage(ctx, connect.NewRequest(&zettelv1.GetFeedPageRequest{Workspace: ref(), Feed: feed, Page: &zettelv1.GetFeedPageRequest_First{First: &zettelv1.GetFeedPageFirst{}}})))
		}},
	}
	for _, call := range calls {
		for _, tc := range []struct {
			name string
			feed *frontendv1.FeedId
			want bool
		}{
			{name: "a child's feed, the page another daemon's", feed: childRowID("ws-child"), want: true},
			{name: "the page's own feed, which that daemon serves", feed: feedAddressFor(testWorkspaceID), want: false},
		} {
			t.Run(call.name+"/"+tc.name, func(t *testing.T) {
				// Arrange
				h := newHarness(t, func(d *Deps) {
					d.Ownership = standingOf{testWorkspaceID: workspaceapi.StandingNotYetAdopted}
				})
				registerChild(h, "ws-child", testWorkspaceID)
				h.Feed.page = page()
				h.Feed.token = &zettelv1.FeedWatchToken{Value: "ft-1", Instance: string(testInstance)}

				// Act
				resp, err := call.call(h, tc.feed)

				// Assert
				if err != nil || succeeded(resp) != tc.want {
					t.Fatalf("(%v) answered %v, want success %v", err, resp, tc.want)
				}
			})
		}
	}
}
