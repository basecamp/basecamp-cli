package admission

import (
	"context"
	"errors"
	"strconv"
	"testing"
	"time"

	"github.com/basecamp/basecamp-sdk/go/pkg/basecamp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// catalog is every public type bc3's account event feed serves
// (Event::EventType::KINDS plus boost.created), as of bc3 master.
var catalog = []string{
	"comment.created",
	"comment.content_changed",
	"message.created",
	"message.content_changed",
	"message.subject_changed",
	"todo.created",
	"todo.completed",
	"todo.moved",
	"todo.content_changed",
	"todo.description_changed",
	"todo.scheduled",
	"todo.rescheduled",
	"todo.unscheduled",
	"todo.assignment_changed",
	"card.created",
	"card.completed",
	"card.moved",
	"card.content_changed",
	"card.title_changed",
	"card.due_on_changed",
	"card.assignment_changed",
	"chat.line.created",
	"question.created",
	"question.answer.created",
	"boost.created",
}

const (
	recordingID int64 = 9001
	parentID    int64 = 9000
	campfireID  int64 = 8000
	eventID     int64 = 424242
)

// TestEveryCatalogueTypeHasAVerdict runs one operator-performed event of every
// cataloged type, in a served project, through admission. The v1 matrix types
// are admitted under their trigger; everything else is discarded at the gate
// for the price of its pointer.
func TestEveryCatalogueTypeHasAVerdict(t *testing.T) {
	admitted := map[string]Trigger{
		"comment.created":         TriggerMentioned,
		"message.created":         TriggerMentioned,
		"todo.created":            TriggerMentioned,
		"card.created":            TriggerMentioned,
		"chat.line.created":       TriggerMentioned,
		"todo.assignment_changed": TriggerAssigned,
		"card.assignment_changed": TriggerAssigned,
		"todo.completed":          TriggerCompleted,
		"card.completed":          TriggerCompleted,
		"boost.created":           TriggerBoosted,
	}
	require.Len(t, V1Matrix(), len(admitted), "the matrix and this table must name the same types")

	for _, eventType := range catalog {
		t.Run(eventType, func(t *testing.T) {
			f := newFakeReads()
			s := summaryWith(recordingID, servedProj, "Kanban::Card", operatorID, "<div>please look "+mentionOf(t, agentID)+"</div>")
			s.Parent = &basecamp.Parent{ID: parentID}
			s.CampfireID = campfireID
			s.Assignees = []basecamp.Person{{ID: agentID}}
			f.summaries[recordingID] = s
			f.assignments[eventID] = []int64{agentID}
			ev := Event{ID: eventID, EventType: eventType, BucketID: servedProj, RecordingID: recordingID, CreatorID: operatorID}
			if eventType == "boost.created" {
				// The operator boosts the agent's card; the boost is the content.
				s.Creator = person(agentID)
				f.boosts[boostID] = &basecamp.Boost{
					ID: boostID, Content: "please look", Booster: person(operatorID),
					Recording: &basecamp.Parent{ID: recordingID, Type: "Kanban::Card"},
				}
				ev.Details = boostDetailsJSON(boostID, nil)
			}

			v := decide(t, newAdmitter(t, basePolicy(), f), ev)

			want, inMatrix := admitted[eventType]
			if !inMatrix {
				assert.Equal(t, StateDiscarded, v.State)
				assert.Equal(t, ReasonNotInMatrix, v.Reason)
				assert.Zero(t, f.totalReads(), "a type outside the matrix must cost no read")
				return
			}
			assert.Equal(t, StateAdmitted, v.State, "reason %q", v.Reason)
			assert.Equal(t, want, v.Trigger)
			assert.Equal(t, operatorID, v.RequesterID)
			assert.True(t, v.Served)
			assert.Equal(t, "internal", v.Class)
			require.NotNil(t, v.Snapshot)
			assert.Contains(t, v.Snapshot.Content, "please look")
		})
	}
}

func TestMentionIsMatchedByPersonIDNeverByName(t *testing.T) {
	f := newFakeReads()
	// The agent's name, typed and inside someone else's mention figure: no
	// attachment names the agent's Person id.
	content := `<div>@Marie Chef (Agent) please <bc-attachment sgid="` + basecampSGID(strangerID) +
		`" content-type="application/vnd.basecamp.mention"><figure><img alt="Marie Chef (Agent)">Marie Chef (Agent)</figure></bc-attachment></div>`
	s := summaryWith(recordingID, servedProj, "Message", operatorID, content)
	require.Equal(t, []int64{strangerID}, s.MentionedPersonIDs)
	f.summaries[recordingID] = s

	v := decide(t, newAdmitter(t, basePolicy(), f), Event{
		ID: eventID, EventType: "message.created", BucketID: servedProj, RecordingID: recordingID, CreatorID: operatorID,
	})
	assert.Equal(t, StateDiscarded, v.State)
	assert.Equal(t, ReasonNotAddressed, v.Reason)
}

func TestPublishedDraft(t *testing.T) {
	// Publishing a draft is served as message.created (bc3 maps message_active
	// to it). What decides is the recording's status when admission reads it.
	for _, tc := range []struct {
		status string
		state  State
		reason Reason
	}{
		{"active", StateAdmitted, ""},
		{"drafted", StateDiscarded, ReasonStale},
		{"trashed", StateDiscarded, ReasonStale},
	} {
		t.Run(tc.status, func(t *testing.T) {
			f := newFakeReads()
			s := summaryWith(recordingID, servedProj, "Message", operatorID, mentionOf(t, agentID))
			s.Status = basecamp.RecordingStatus(tc.status)
			f.summaries[recordingID] = s

			v := decide(t, newAdmitter(t, basePolicy(), f), Event{
				ID: eventID, EventType: "message.created", BucketID: servedProj, RecordingID: recordingID, CreatorID: operatorID,
			})
			assert.Equal(t, tc.state, v.State)
			assert.Equal(t, tc.reason, v.Reason)
			if tc.state == StateAdmitted {
				assert.Equal(t, TriggerMentioned, v.Trigger)
				assert.True(t, v.Acknowledge)
				assert.Equal(t, &ReplyDestination{Kind: ReplyComment, RecordingID: recordingID}, v.Reply)
				assert.Equal(t, "recording:9001", v.ConversationKey)
			} else {
				assert.Nil(t, v.Snapshot, "a stale record keeps no content")
			}
		})
	}
}

func TestChatLine(t *testing.T) {
	ev := Event{ID: eventID, EventType: "chat.line.created", BucketID: servedProj, RecordingID: recordingID, CreatorID: operatorID}

	t.Run("mention in a line is answered in its Campfire", func(t *testing.T) {
		f := newFakeReads()
		s := summaryWith(recordingID, servedProj, "Chat::Lines::RichText", operatorID, mentionOf(t, agentID))
		s.CampfireID = campfireID
		f.summaries[recordingID] = s

		v := decide(t, newAdmitter(t, basePolicy(), f), ev)
		assert.Equal(t, StateAdmitted, v.State)
		assert.Equal(t, &ReplyDestination{Kind: ReplyChatLine, RecordingID: campfireID}, v.Reply)
		assert.Equal(t, "campfire:8000", v.ConversationKey)
	})

	t.Run("a line under no visible Campfire is blocked, not retried in place", func(t *testing.T) {
		f := newFakeReads()
		f.summaryErrs = []error{&basecamp.UnresolvedRecordingError{BucketID: servedProj, RecordingID: recordingID}}

		v := decide(t, newAdmitter(t, basePolicy(), f), ev)
		assert.Equal(t, StateBlocked, v.State)
		assert.Equal(t, ReasonReadUnresolved, v.Reason)
		assert.Equal(t, 1, f.summaryCalls)
		_, retried := NextBlockedRetry(v.Reason, testNow, testNow, time.Time{})
		assert.True(t, retried, "read_unresolved is recovered like read_failed")
	})

	t.Run("a resolved line without its Campfire cannot be answered", func(t *testing.T) {
		f := newFakeReads()
		f.summaries[recordingID] = summaryWith(recordingID, servedProj, "Chat::Lines::RichText", operatorID, mentionOf(t, agentID))

		v := decide(t, newAdmitter(t, basePolicy(), f), ev)
		assert.Equal(t, StateBlocked, v.State)
		assert.Equal(t, ReasonReadFailed, v.Reason)
	})
}

func TestAssignments(t *testing.T) {
	ev := func(performer int64) Event {
		return Event{ID: eventID, EventType: "card.assignment_changed", BucketID: servedProj, RecordingID: recordingID, CreatorID: performer}
	}
	card := func(f *fakeReads) {
		f.summaries[recordingID] = summaryWith(recordingID, servedProj, "Kanban::Card", strangerID, "<div>a card</div>")
	}

	t.Run("an assignment that adds someone else is discarded", func(t *testing.T) {
		f := newFakeReads()
		card(f)
		f.assignments[eventID] = []int64{strangerID}
		// The agent is a current assignee from an earlier assignment; that is
		// not evidence this event added it.
		f.summaries[recordingID].Assignees = []basecamp.Person{{ID: agentID}, {ID: strangerID}}

		v := decide(t, newAdmitter(t, basePolicy(), f), ev(operatorID))
		assert.Equal(t, StateDiscarded, v.State)
		assert.Equal(t, ReasonNotAddressed, v.Reason)
	})

	t.Run("the operator assigning the agent admits it", func(t *testing.T) {
		f := newFakeReads()
		card(f)
		f.assignments[eventID] = []int64{strangerID, agentID}
		f.summaries[recordingID].Assignees = []basecamp.Person{{ID: strangerID}, {ID: agentID}}

		v := decide(t, newAdmitter(t, basePolicy(), f), ev(operatorID))
		assert.Equal(t, StateAdmitted, v.State)
		assert.Equal(t, TriggerAssigned, v.Trigger)
		assert.True(t, v.Acknowledge)
		assert.Equal(t, &ReplyDestination{Kind: ReplyComment, RecordingID: recordingID}, v.Reply)
	})

	t.Run("added by the event but unassigned since is not admitted", func(t *testing.T) {
		f := newFakeReads()
		card(f)
		f.assignments[eventID] = []int64{agentID}

		v := decide(t, newAdmitter(t, basePolicy(), f), ev(operatorID))
		assert.Equal(t, StateDiscarded, v.State)
		assert.Equal(t, ReasonNotAddressed, v.Reason)
	})

	t.Run("an event not found within the bound is blocked, not judged from current assignees", func(t *testing.T) {
		f := newFakeReads()
		card(f)
		f.summaries[recordingID].Assignees = []basecamp.Person{{ID: agentID}}

		v := decide(t, newAdmitter(t, basePolicy(), f), ev(operatorID))
		assert.Equal(t, StateBlocked, v.State)
		assert.Equal(t, ReasonDeltaUnverified, v.Reason)
	})

	t.Run("assignments are operator-only in every trust mode", func(t *testing.T) {
		for _, tc := range []struct {
			name      string
			policy    func(*Policy)
			performer int64
		}{
			{"allowlisted person", func(p *Policy) {
				p.Trust = Trust{Mode: TrustAllowlist, OperatorID: operatorID, AllowlistIDs: []int64{allowedID}}
			}, allowedID},
			{"project member", func(p *Policy) { p.Trust = Trust{Mode: TrustProject, OperatorID: operatorID} }, memberID},
			{"stranger", func(*Policy) {}, strangerID},
		} {
			t.Run(tc.name, func(t *testing.T) {
				f := newFakeReads()
				card(f)
				f.members[servedProj] = map[int64]bool{memberID: true}
				f.assignments[eventID] = []int64{agentID}
				p := basePolicy()
				tc.policy(&p)

				v := decide(t, newAdmitter(t, p, f), ev(tc.performer))
				assert.Equal(t, StateDiscarded, v.State)
				assert.Equal(t, ReasonAssignmentNotOperator, v.Reason)
				assert.Zero(t, f.totalReads(), "the gate refuses a non-operator assignment without a read")
			})
		}
	})
}

func TestAReadThatFailsFiveTimesBlocks(t *testing.T) {
	ev := Event{ID: eventID, EventType: "card.created", BucketID: servedProj, RecordingID: recordingID, CreatorID: operatorID}

	t.Run("five failures", func(t *testing.T) {
		f := newFakeReads()
		f.summaryErrs = []error{errTransport, errTransport, errTransport, errTransport, errTransport, nil}
		f.summaries[recordingID] = summaryWith(recordingID, servedProj, "Kanban::Card", operatorID, mentionOf(t, agentID))

		var waits int
		a, err := NewAdmitter(basePolicy(), f.reads(), WithSleep(func(context.Context, time.Duration) error { waits++; return nil }))
		require.NoError(t, err)
		v := decide(t, a, ev)
		assert.Equal(t, StateBlocked, v.State)
		assert.Equal(t, ReasonReadFailed, v.Reason)
		assert.Equal(t, DefaultReadAttempts, f.summaryCalls)
		assert.Equal(t, DefaultReadAttempts-1, waits, "a backoff between attempts, none after the last")
	})

	t.Run("four failures then an answer", func(t *testing.T) {
		f := newFakeReads()
		f.summaryErrs = []error{errTransport, errTransport, errTransport, errTransport}
		f.summaries[recordingID] = summaryWith(recordingID, servedProj, "Kanban::Card", operatorID, mentionOf(t, agentID))

		v := decide(t, newAdmitter(t, basePolicy(), f), ev)
		assert.Equal(t, StateAdmitted, v.State)
		assert.Equal(t, 5, f.summaryCalls)
	})

	t.Run("a failed subscription read blocks too", func(t *testing.T) {
		f := newFakeReads()
		f.summaries[recordingID] = summaryWith(recordingID, servedProj, "Kanban::Card", operatorID, "<div>done</div>")
		f.subErr = errTransport

		v := decide(t, newAdmitter(t, basePolicy(), f), Event{ID: eventID, EventType: "card.completed", BucketID: servedProj, RecordingID: recordingID, CreatorID: operatorID})
		assert.Equal(t, StateBlocked, v.State)
		assert.Equal(t, ReasonReadFailed, v.Reason)
		assert.Len(t, f.subCalls, DefaultReadAttempts)
	})

	t.Run("a failed assignment read blocks too", func(t *testing.T) {
		f := newFakeReads()
		f.summaries[recordingID] = summaryWith(recordingID, servedProj, "Kanban::Card", operatorID, "<div>card</div>")
		f.assignErr = errTransport

		v := decide(t, newAdmitter(t, basePolicy(), f), Event{ID: eventID, EventType: "card.assignment_changed", BucketID: servedProj, RecordingID: recordingID, CreatorID: operatorID})
		assert.Equal(t, StateBlocked, v.State)
		assert.Equal(t, ReasonReadFailed, v.Reason)
		assert.Equal(t, DefaultReadAttempts, f.assignCalls)
	})

	t.Run("a recording in another bucket is blocked, without retrying in place", func(t *testing.T) {
		f := newFakeReads()
		f.summaryErrs = []error{&basecamp.BucketMismatchError{BucketID: 1}}

		v := decide(t, newAdmitter(t, basePolicy(), f), ev)
		assert.Equal(t, StateBlocked, v.State)
		assert.Equal(t, ReasonBucketMismatch, v.Reason)
		assert.Equal(t, 1, f.summaryCalls)
	})

	t.Run("a pointer with no typed read is blocked, without retrying in place", func(t *testing.T) {
		f := newFakeReads()
		f.summaryErrs = []error{&basecamp.RecordingRoutingError{Err: basecamp.ErrUnknownRecordingType}}

		v := decide(t, newAdmitter(t, basePolicy(), f), ev)
		assert.Equal(t, StateBlocked, v.State)
		assert.Equal(t, ReasonUnroutable, v.Reason)
		assert.Equal(t, 1, f.summaryCalls)
	})

	t.Run("a 404 is blocked at once, not after five backoffs", func(t *testing.T) {
		f := newFakeReads() // no summary: the fake answers 404

		v := decide(t, newAdmitter(t, basePolicy(), f), ev)
		assert.Equal(t, StateBlocked, v.State)
		assert.Equal(t, ReasonReadFailed, v.Reason)
		assert.Equal(t, 1, f.summaryCalls)
	})

	for _, code := range []string{basecamp.CodeAuth, basecamp.CodeForbidden} {
		t.Run("a "+code+" is blocked at once", func(t *testing.T) {
			f := newFakeReads()
			for range DefaultReadAttempts {
				f.summaryErrs = append(f.summaryErrs, &basecamp.Error{Code: code, Message: code})
			}

			v := decide(t, newAdmitter(t, basePolicy(), f), ev)
			assert.Equal(t, StateBlocked, v.State)
			assert.Equal(t, ReasonReadFailed, v.Reason)
			assert.Equal(t, 1, f.summaryCalls)
		})
	}

	t.Run("a canceled context during a subscription read is not a verdict", func(t *testing.T) {
		f := newFakeReads()
		f.summaries[recordingID] = summaryWith(recordingID, servedProj, "Kanban::Card", operatorID, "<div>done</div>")
		f.subErr = errTransport
		ctx, cancel := context.WithCancel(context.Background())
		a, err := NewAdmitter(basePolicy(), f.reads(), WithSleep(func(context.Context, time.Duration) error {
			cancel()
			return ctx.Err()
		}))
		require.NoError(t, err)
		_, err = a.Decide(ctx, Event{ID: eventID, EventType: "card.completed", BucketID: servedProj, RecordingID: recordingID, CreatorID: operatorID})
		require.ErrorIs(t, err, context.Canceled)
	})

	t.Run("a canceled context during an assignment read is not a verdict", func(t *testing.T) {
		f := newFakeReads()
		f.summaries[recordingID] = summaryWith(recordingID, servedProj, "Kanban::Card", operatorID, "<div>card</div>")
		f.assignErr = errTransport
		ctx, cancel := context.WithCancel(context.Background())
		a, err := NewAdmitter(basePolicy(), f.reads(), WithSleep(func(context.Context, time.Duration) error {
			cancel()
			return ctx.Err()
		}))
		require.NoError(t, err)
		_, err = a.Decide(ctx, Event{ID: eventID, EventType: "card.assignment_changed", BucketID: servedProj, RecordingID: recordingID, CreatorID: operatorID})
		require.ErrorIs(t, err, context.Canceled)
	})

	t.Run("a canceled context is not a verdict", func(t *testing.T) {
		f := newFakeReads()
		f.summaryErrs = []error{errTransport, errTransport}
		ctx, cancel := context.WithCancel(context.Background())
		a, err := NewAdmitter(basePolicy(), f.reads(), WithSleep(func(context.Context, time.Duration) error {
			cancel()
			return ctx.Err()
		}))
		require.NoError(t, err)
		_, err = a.Decide(ctx, ev)
		require.ErrorIs(t, err, context.Canceled)
	})
}

func TestCompletions(t *testing.T) {
	completion := func(bucket, performer int64) Event {
		return Event{ID: eventID, EventType: "todo.completed", BucketID: bucket, RecordingID: recordingID, CreatorID: performer}
	}
	todo := func(f *fakeReads, bucket int64) *basecamp.RecordingSummary {
		s := summaryWith(recordingID, bucket, "Todo", strangerID, "<div>ship it</div>")
		f.summaries[recordingID] = s
		return s
	}

	t.Run("by someone outside the trust set: discarded at the gate", func(t *testing.T) {
		f := newFakeReads()
		todo(f, watchedProj).Assignees = []basecamp.Person{{ID: agentID}}

		v := decide(t, newAdmitter(t, basePolicy(), f), completion(watchedProj, strangerID))
		assert.Equal(t, StateDiscarded, v.State)
		assert.Equal(t, ReasonUntrustedPerformer, v.Reason)
		assert.Zero(t, f.totalReads())
	})

	t.Run("the agent has no stake: discarded", func(t *testing.T) {
		f := newFakeReads()
		todo(f, servedProj)

		v := decide(t, newAdmitter(t, basePolicy(), f), completion(servedProj, operatorID))
		assert.Equal(t, StateDiscarded, v.State)
		assert.Equal(t, ReasonNotAddressed, v.Reason)
		assert.Equal(t, []int64{recordingID}, f.subCalls, "the subscription asked is the completed recording's own")
	})

	t.Run("assigned to the agent: admitted with no subscription read", func(t *testing.T) {
		f := newFakeReads()
		todo(f, servedProj).Assignees = []basecamp.Person{{ID: strangerID}, {ID: agentID}}

		v := decide(t, newAdmitter(t, basePolicy(), f), completion(servedProj, operatorID))
		assert.Equal(t, StateAdmitted, v.State)
		assert.Equal(t, TriggerCompleted, v.Trigger)
		assert.Empty(t, f.subCalls)
	})

	t.Run("subscribed: admitted", func(t *testing.T) {
		f := newFakeReads()
		todo(f, servedProj)
		f.subscriptions[recordingID] = true

		v := decide(t, newAdmitter(t, basePolicy(), f), completion(servedProj, operatorID))
		assert.Equal(t, StateAdmitted, v.State)
		assert.Equal(t, TriggerCompleted, v.Trigger)
	})

	t.Run("in a watch_completions project the agent is not otherwise on: admitted, no stake read", func(t *testing.T) {
		f := newFakeReads()
		todo(f, watchedProj)

		v := decide(t, newAdmitter(t, basePolicy(), f), Event{ID: eventID, EventType: "card.completed", BucketID: watchedProj, RecordingID: recordingID, CreatorID: operatorID})
		assert.Equal(t, StateAdmitted, v.State)
		assert.Equal(t, TriggerCompleted, v.Trigger)
		assert.False(t, v.Acknowledge, "a completion is not a request: no acknowledgement, no guard")
		assert.Equal(t, &ReplyDestination{Kind: ReplyComment, RecordingID: recordingID}, v.Reply)
		assert.True(t, v.Served)
		assert.Empty(t, f.subCalls)
		assert.Equal(t, 1, f.summaryCalls)
	})

	t.Run("in a project with no route: discarded before any read", func(t *testing.T) {
		f := newFakeReads()
		todo(f, unservedProj).Assignees = []basecamp.Person{{ID: agentID}}

		v := decide(t, newAdmitter(t, basePolicy(), f), completion(unservedProj, operatorID))
		assert.Equal(t, StateDiscarded, v.State)
		assert.Equal(t, ReasonNoRoute, v.Reason)
		assert.Zero(t, f.totalReads())
	})

	t.Run("by an allowlisted person: trusted like any other trigger, not operator-only", func(t *testing.T) {
		f := newFakeReads()
		todo(f, watchedProj)
		p := basePolicy()
		p.Trust = Trust{Mode: TrustAllowlist, OperatorID: operatorID, AllowlistIDs: []int64{allowedID}}

		v := decide(t, newAdmitter(t, p, f), completion(watchedProj, allowedID))
		assert.Equal(t, StateAdmitted, v.State)
	})
}

func TestTheAgentNeverAuthorizesItself(t *testing.T) {
	p := basePolicy()
	p.Trust = Trust{Mode: TrustAllowlist, OperatorID: operatorID, AllowlistIDs: []int64{allowedID}}

	for _, tc := range []struct {
		name   string
		ev     Event
		reason Reason
	}{
		{"created by the agent", Event{CreatorID: agentID}, ReasonAgentAuthored},
		{"created by the agent, performed by another agent", Event{CreatorID: agentID, PerformedByID: ptr(otherAgent)}, ReasonAgentAuthored},
		{"performed by the agent for the operator", Event{CreatorID: operatorID, PerformedByID: ptr(agentID)}, ReasonAgentAuthored},
		{"an agent actor on the push lane", Event{CreatorID: operatorID, ActorType: ActorTypeAgent}, ReasonAgentAuthored},
		{"another agent acting for the operator", Event{CreatorID: operatorID, PerformedByID: ptr(otherAgent)}, ReasonDelegated},
	} {
		for _, eventType := range []string{"comment.created", "card.assignment_changed", "card.completed", "chat.line.created"} {
			t.Run(tc.name+"/"+eventType, func(t *testing.T) {
				f := newFakeReads()
				s := summaryWith(recordingID, watchedProj, "Kanban::Card", operatorID, mentionOf(t, agentID))
				s.Parent = &basecamp.Parent{ID: parentID}
				s.CampfireID = campfireID
				s.Assignees = []basecamp.Person{{ID: agentID}}
				f.summaries[recordingID] = s
				f.subscriptions[parentID] = true
				f.assignments[eventID] = []int64{agentID}

				ev := tc.ev
				ev.ID, ev.EventType, ev.BucketID, ev.RecordingID = eventID, eventType, watchedProj, recordingID
				v := decide(t, newAdmitter(t, p, f), ev)
				assert.Equal(t, StateDiscarded, v.State)
				assert.Equal(t, tc.reason, v.Reason)
				assert.Zero(t, f.totalReads())
			})
		}
	}

	t.Run("a policy allowlisting the agent does not validate", func(t *testing.T) {
		bad := basePolicy()
		bad.Trust = Trust{Mode: TrustAllowlist, OperatorID: operatorID, AllowlistIDs: []int64{allowedID, agentID}}
		_, err := NewAdmitter(bad, newFakeReads().reads())
		require.ErrorContains(t, err, "agent's own Person id is in the allowlist")
	})

	t.Run("a policy naming the agent as operator does not validate", func(t *testing.T) {
		bad := basePolicy()
		bad.Trust.OperatorID = agentID
		_, err := NewAdmitter(bad, newFakeReads().reads())
		require.Error(t, err)
	})

	t.Run("content the agent wrote, surfaced by a trusted person, is not an instruction", func(t *testing.T) {
		f := newFakeReads()
		f.summaries[recordingID] = summaryWith(recordingID, servedProj, "Todo", agentID, mentionOf(t, agentID))

		v := decide(t, newAdmitter(t, basePolicy(), f), Event{ID: eventID, EventType: "todo.created", BucketID: servedProj, RecordingID: recordingID, CreatorID: operatorID})
		assert.Equal(t, StateDiscarded, v.State)
		assert.Equal(t, ReasonAgentAuthored, v.Reason)
	})
}

func TestContentAuthorMustBeTrusted(t *testing.T) {
	// A to-do moved in from another project is served as todo.created with the
	// mover as creator. The instruction in it is the original author's.
	ev := Event{ID: eventID, EventType: "todo.created", BucketID: servedProj, RecordingID: recordingID, CreatorID: operatorID}

	t.Run("an untrusted author", func(t *testing.T) {
		f := newFakeReads()
		f.summaries[recordingID] = summaryWith(recordingID, servedProj, "Todo", strangerID, mentionOf(t, agentID))

		v := decide(t, newAdmitter(t, basePolicy(), f), ev)
		assert.Equal(t, StateDiscarded, v.State)
		assert.Equal(t, ReasonUntrustedAuthor, v.Reason)
	})

	t.Run("an author the read did not name is a failed read, not an untrusted one", func(t *testing.T) {
		f := newFakeReads()
		s := summaryWith(recordingID, servedProj, "Todo", strangerID, mentionOf(t, agentID))
		s.Creator = nil
		f.summaries[recordingID] = s

		v := decide(t, newAdmitter(t, basePolicy(), f), ev)
		assert.Equal(t, StateBlocked, v.State)
		assert.Equal(t, ReasonReadFailed, v.Reason)
		assert.Nil(t, v.Snapshot)
	})

	t.Run("operator-written content moved in by an allowlisted person", func(t *testing.T) {
		f := newFakeReads()
		f.summaries[recordingID] = summaryWith(recordingID, servedProj, "Todo", operatorID, mentionOf(t, agentID))
		p := basePolicy()
		p.Trust = Trust{Mode: TrustAllowlist, OperatorID: operatorID, AllowlistIDs: []int64{allowedID}}
		moved := ev
		moved.CreatorID = allowedID

		v := decide(t, newAdmitter(t, p, f), moved)
		assert.Equal(t, StateAdmitted, v.State)
	})

	t.Run("content written by another Agent principal", func(t *testing.T) {
		f := newFakeReads()
		s := summaryWith(recordingID, servedProj, "Todo", otherAgent, mentionOf(t, agentID))
		s.Creator.PersonableType = "Agent"
		f.summaries[recordingID] = s
		p := basePolicy()
		p.Trust = Trust{Mode: TrustAllowlist, OperatorID: operatorID, AllowlistIDs: []int64{otherAgent}}

		v := decide(t, newAdmitter(t, p, f), ev)
		assert.Equal(t, StateDiscarded, v.State)
		assert.Equal(t, ReasonAgentAuthored, v.Reason)
	})

	t.Run("an allowlisted author moved in by the operator", func(t *testing.T) {
		f := newFakeReads()
		f.summaries[recordingID] = summaryWith(recordingID, servedProj, "Todo", allowedID, mentionOf(t, agentID))
		p := basePolicy()
		p.Trust = Trust{Mode: TrustAllowlist, OperatorID: operatorID, AllowlistIDs: []int64{allowedID}}

		v := decide(t, newAdmitter(t, p, f), ev)
		assert.Equal(t, StateAdmitted, v.State)
	})

	t.Run("a subscription comment by an untrusted author", func(t *testing.T) {
		f := newFakeReads()
		s := summaryWith(recordingID, servedProj, "Comment", strangerID, "<div>go</div>")
		s.Parent = &basecamp.Parent{ID: parentID}
		f.summaries[recordingID] = s
		f.subscriptions[parentID] = true

		v := decide(t, newAdmitter(t, basePolicy(), f), Event{ID: eventID, EventType: "comment.created", BucketID: servedProj, RecordingID: recordingID, CreatorID: operatorID})
		assert.Equal(t, StateDiscarded, v.State)
		assert.Equal(t, ReasonUntrustedAuthor, v.Reason)
	})
}

func TestProjectTrustMode(t *testing.T) {
	p := basePolicy()
	p.Trust = Trust{Mode: TrustProject, OperatorID: operatorID}
	comment := func(performer int64) Event {
		return Event{ID: eventID, EventType: "comment.created", BucketID: servedProj, RecordingID: recordingID, CreatorID: performer}
	}
	setup := func(t *testing.T, author int64) *fakeReads {
		f := newFakeReads()
		s := summaryWith(recordingID, servedProj, "Comment", author, mentionOf(t, agentID))
		s.Parent = &basecamp.Parent{ID: parentID}
		f.summaries[recordingID] = s
		f.members[servedProj] = map[int64]bool{memberID: true}
		return f
	}

	t.Run("a non-client member is trusted after the membership read", func(t *testing.T) {
		f := setup(t, memberID)
		v := decide(t, newAdmitter(t, p, f), comment(memberID))
		assert.Equal(t, StateAdmitted, v.State)
		assert.Equal(t, 1, f.memberCalls)
	})

	t.Run("someone membership does not confirm is not, and costs no recording read", func(t *testing.T) {
		f := setup(t, clientID)
		v := decide(t, newAdmitter(t, p, f), comment(clientID))
		assert.Equal(t, StateDiscarded, v.State)
		assert.Equal(t, ReasonUntrustedPerformer, v.Reason)
		assert.Zero(t, f.summaryCalls)
	})

	t.Run("another agent on the poll lane, as the recording's author", func(t *testing.T) {
		// No actor type on the poll lane; the membership read below says yes
		// for the performer, and only the author's type gives it away.
		f := setup(t, otherAgent)
		f.summaries[recordingID].Creator.PersonableType = "Agent"
		f.members[servedProj][otherAgent] = true
		v := decide(t, newAdmitter(t, p, f), comment(otherAgent))
		assert.Equal(t, StateDiscarded, v.State)
		assert.Equal(t, ReasonAgentAuthored, v.Reason)
	})

	t.Run("a refusal the membership read could not verify is held", func(t *testing.T) {
		f := setup(t, memberID)
		f.memberErr = ErrMembershipUnverified
		v := decide(t, newAdmitter(t, p, f), comment(memberID))
		assert.Equal(t, StateBlocked, v.State)
		assert.Equal(t, ReasonTrustUnverified, v.Reason)
		assert.Equal(t, 1, f.memberCalls, "an answer, not a failure: not retried in place")
		_, timed := NextBlockedRetry(v.Reason, testNow, testNow, time.Time{})
		assert.True(t, timed)
	})

	t.Run("a membership read that fails blocks rather than discards", func(t *testing.T) {
		f := setup(t, memberID)
		f.memberErr = errTransport
		v := decide(t, newAdmitter(t, p, f), comment(memberID))
		assert.Equal(t, StateBlocked, v.State)
		assert.Equal(t, ReasonReadFailed, v.Reason)
	})

	t.Run("an author membership read that fails blocks rather than discards", func(t *testing.T) {
		f := setup(t, memberID)
		f.memberErr = errTransport
		v := decide(t, newAdmitter(t, p, f), comment(operatorID))
		assert.Equal(t, StateBlocked, v.State)
		assert.Equal(t, ReasonReadFailed, v.Reason)
		assert.Equal(t, 1, f.summaryCalls, "the operator's own trust needed no read; the author's did")
	})

	t.Run("the operator needs no membership read", func(t *testing.T) {
		f := setup(t, operatorID)
		v := decide(t, newAdmitter(t, p, f), comment(operatorID))
		assert.Equal(t, StateAdmitted, v.State)
		assert.Zero(t, f.memberCalls)
	})

	t.Run("project mode requires the membership read", func(t *testing.T) {
		reads := newFakeReads().reads()
		reads.Members = nil
		_, err := NewAdmitter(p, reads)
		require.Error(t, err)
	})
}

func TestSubscribedComments(t *testing.T) {
	comment := Event{ID: eventID, EventType: "comment.created", BucketID: servedProj, RecordingID: recordingID, CreatorID: operatorID}
	setup := func(content string) *fakeReads {
		f := newFakeReads()
		s := summaryWith(recordingID, servedProj, "Comment", operatorID, content)
		s.Parent = &basecamp.Parent{ID: parentID}
		f.summaries[recordingID] = s
		return f
	}

	t.Run("a comment on a recording the agent follows", func(t *testing.T) {
		f := setup("<div>next step?</div>")
		f.subscriptions[parentID] = true

		v := decide(t, newAdmitter(t, basePolicy(), f), comment)
		assert.Equal(t, StateAdmitted, v.State)
		assert.Equal(t, TriggerSubscribed, v.Trigger)
		assert.False(t, v.Acknowledge)
		assert.Equal(t, []int64{parentID}, f.subCalls, "the subscription asked is the commented recording's")
		assert.Equal(t, &ReplyDestination{Kind: ReplyComment, RecordingID: parentID}, v.Reply)
		assert.Equal(t, "recording:9000", v.ConversationKey)
	})

	t.Run("a mention wins and needs no subscription read", func(t *testing.T) {
		f := setup(mentionOf(t, agentID))
		f.subscriptions[parentID] = true

		v := decide(t, newAdmitter(t, basePolicy(), f), comment)
		assert.Equal(t, TriggerMentioned, v.Trigger)
		assert.Empty(t, f.subCalls)
	})

	t.Run("not followed", func(t *testing.T) {
		f := setup("<div>chatter</div>")
		v := decide(t, newAdmitter(t, basePolicy(), f), comment)
		assert.Equal(t, StateDiscarded, v.State)
		assert.Equal(t, ReasonNotAddressed, v.Reason)
		assert.Nil(t, v.Snapshot, "a discarded record keeps no content")
		assert.Empty(t, v.Trigger)
	})

	t.Run("in an unservedProj project only the mention is considered", func(t *testing.T) {
		f := setup("<div>chatter</div>")
		f.summaries[recordingID].Bucket = &basecamp.Bucket{ID: unservedProj}
		f.subscriptions[parentID] = true
		ev := comment
		ev.BucketID = unservedProj

		v := decide(t, newAdmitter(t, basePolicy(), f), ev)
		assert.Equal(t, StateDiscarded, v.State)
		assert.Equal(t, ReasonNotAddressed, v.Reason)
		assert.Empty(t, f.subCalls)
	})
}

func TestNoRoute(t *testing.T) {
	t.Run("a mention in an unservedProj project is blocked and keeps no content", func(t *testing.T) {
		f := newFakeReads()
		f.summaries[recordingID] = summaryWith(recordingID, unservedProj, "Kanban::Card", operatorID, mentionOf(t, agentID))

		v := decide(t, newAdmitter(t, basePolicy(), f), Event{ID: eventID, EventType: "card.created", BucketID: unservedProj, RecordingID: recordingID, CreatorID: operatorID})
		assert.Equal(t, StateBlocked, v.State)
		assert.Equal(t, ReasonNoRoute, v.Reason)
		assert.False(t, v.Served)
		assert.Nil(t, v.Snapshot, "only an admitted record carries content; this one is read again when a route appears")
		assert.NotNil(t, v.Reply, "the holding reply needs a destination")
		assert.Equal(t, TriggerMentioned, v.Trigger)
		assert.NotEmpty(t, v.RecordingURL)
	})

	t.Run("an assignment in an unservedProj project is blocked", func(t *testing.T) {
		f := newFakeReads()
		f.summaries[recordingID] = summaryWith(recordingID, unservedProj, "Todo", strangerID, "<div>todo</div>")
		f.summaries[recordingID].Assignees = []basecamp.Person{{ID: agentID}}
		f.assignments[eventID] = []int64{agentID}

		v := decide(t, newAdmitter(t, basePolicy(), f), Event{ID: eventID, EventType: "todo.assignment_changed", BucketID: unservedProj, RecordingID: recordingID, CreatorID: operatorID})
		assert.Equal(t, StateBlocked, v.State)
		assert.Equal(t, ReasonNoRoute, v.Reason)
	})
}

func TestScope(t *testing.T) {
	f := newFakeReads()
	p := basePolicy()
	p.Buckets = []int64{watchedProj}

	v := decide(t, newAdmitter(t, p, f), Event{ID: eventID, EventType: "card.created", BucketID: servedProj, RecordingID: recordingID, CreatorID: operatorID})
	assert.Equal(t, StateDiscarded, v.State)
	assert.Equal(t, ReasonOutOfScope, v.Reason)
	assert.Zero(t, f.totalReads())
}

func TestInvalidPointer(t *testing.T) {
	f := newFakeReads()
	v := decide(t, newAdmitter(t, basePolicy(), f), Event{ID: eventID, EventType: "card.created", BucketID: servedProj, CreatorID: operatorID})
	assert.Equal(t, StateDiscarded, v.State)
	assert.Equal(t, ReasonInvalidPointer, v.Reason)
	assert.Zero(t, f.totalReads())
}

func TestMatrixIsACopy(t *testing.T) {
	m := V1Matrix()
	m["card.moved"] = []Rule{{Trigger: "queued"}}
	_, widened := V1Matrix()["card.moved"]
	assert.False(t, widened)
}

func TestAllowlistMode(t *testing.T) {
	p := basePolicy()
	p.Trust = Trust{Mode: TrustAllowlist, OperatorID: operatorID, AllowlistIDs: []int64{allowedID}}
	card := func(performer int64) Event {
		return Event{ID: eventID, EventType: "card.created", BucketID: servedProj, RecordingID: recordingID, CreatorID: performer}
	}

	t.Run("an allowlisted person is trusted", func(t *testing.T) {
		f := newFakeReads()
		f.summaries[recordingID] = summaryWith(recordingID, servedProj, "Kanban::Card", allowedID, mentionOf(t, agentID))
		v := decide(t, newAdmitter(t, p, f), card(allowedID))
		assert.Equal(t, StateAdmitted, v.State)
		assert.Zero(t, f.memberCalls)
	})

	t.Run("anyone else is not, without a read", func(t *testing.T) {
		f := newFakeReads()
		f.summaries[recordingID] = summaryWith(recordingID, servedProj, "Kanban::Card", memberID, mentionOf(t, agentID))
		f.members[servedProj] = map[int64]bool{memberID: true}
		v := decide(t, newAdmitter(t, p, f), card(memberID))
		assert.Equal(t, StateDiscarded, v.State)
		assert.Equal(t, ReasonUntrustedPerformer, v.Reason)
		assert.Zero(t, f.totalReads())
	})
}

func TestProjectModeContentAuthor(t *testing.T) {
	p := basePolicy()
	p.Trust = Trust{Mode: TrustProject, OperatorID: operatorID}
	movedIn := Event{ID: eventID, EventType: "todo.created", BucketID: servedProj, RecordingID: recordingID, CreatorID: operatorID}

	for _, tc := range []struct {
		author int64
		state  State
		reason Reason
	}{
		{memberID, StateAdmitted, ""},
		{clientID, StateDiscarded, ReasonUntrustedAuthor},
	} {
		t.Run(strconv.FormatInt(tc.author, 10), func(t *testing.T) {
			f := newFakeReads()
			f.summaries[recordingID] = summaryWith(recordingID, servedProj, "Todo", tc.author, mentionOf(t, agentID))
			f.members[servedProj] = map[int64]bool{memberID: true}

			v := decide(t, newAdmitter(t, p, f), movedIn)
			assert.Equal(t, tc.state, v.State)
			assert.Equal(t, tc.reason, v.Reason)
			assert.Equal(t, 1, f.memberCalls, "the author's membership is read; the operator's is not")
		})
	}
}

func TestSubscribedNeverStandsInForARefusedMention(t *testing.T) {
	// With a matrix where subscription is the only rule, a comment that
	// mentions the agent is still not a subscription trigger.
	f := newFakeReads()
	s := summaryWith(recordingID, servedProj, "Comment", operatorID, mentionOf(t, agentID))
	s.Parent = &basecamp.Parent{ID: parentID}
	f.summaries[recordingID] = s
	f.subscriptions[parentID] = true

	a, err := NewAdmitter(basePolicy(), f.reads(), WithMatrix(Matrix{"comment.created": {ruleSubscribed}}))
	require.NoError(t, err)
	v := decide(t, a, Event{ID: eventID, EventType: "comment.created", BucketID: servedProj, RecordingID: recordingID, CreatorID: operatorID})
	assert.Equal(t, StateDiscarded, v.State)
	assert.Equal(t, ReasonNotAddressed, v.Reason)
	assert.Empty(t, f.subCalls)
}

func TestASubscriptionRuleWithoutAParentBlocks(t *testing.T) {
	// A later matrix row may put the subscribed rule on a type the
	// completeness check does not key on; the rule guards itself.
	f := newFakeReads()
	f.summaries[recordingID] = summaryWith(recordingID, servedProj, "Message", operatorID, "<div>news</div>")
	a, err := NewAdmitter(basePolicy(), f.reads(), WithMatrix(Matrix{"message.created": {ruleSubscribed}}))
	require.NoError(t, err)

	var v Verdict
	require.NotPanics(t, func() {
		v = decide(t, a, Event{ID: eventID, EventType: "message.created", BucketID: servedProj, RecordingID: recordingID, CreatorID: operatorID})
	})
	assert.Equal(t, StateBlocked, v.State)
	assert.Equal(t, ReasonReadFailed, v.Reason)
}

func TestACommentWithoutItsRecordingCannotBeAnswered(t *testing.T) {
	for name, content := range map[string]string{
		"with a mention":    mentionOf(t, agentID),
		"without a mention": "<div>next?</div>",
	} {
		t.Run(name, func(t *testing.T) {
			f := newFakeReads()
			f.summaries[recordingID] = summaryWith(recordingID, servedProj, "Comment", operatorID, content)

			v := decide(t, newAdmitter(t, basePolicy(), f), Event{ID: eventID, EventType: "comment.created", BucketID: servedProj, RecordingID: recordingID, CreatorID: operatorID})
			assert.Equal(t, StateBlocked, v.State)
			assert.Equal(t, ReasonReadFailed, v.Reason)
			assert.Nil(t, v.Snapshot, "a blocked record keeps no content")
			assert.Empty(t, f.subCalls)
		})
	}
}

type nilSummaries struct{ *fakeReads }

func (*nilSummaries) Summarize(context.Context, basecamp.RecordingRef) (*basecamp.RecordingSummary, error) {
	return nil, nil //nolint:nilnil // the shape under test
}

func TestAnEmptySummaryIsAFailedRead(t *testing.T) {
	f := &nilSummaries{fakeReads: newFakeReads()}
	reads := f.reads()
	reads.Summaries = f
	a, err := NewAdmitter(basePolicy(), reads, WithSleep(func(context.Context, time.Duration) error { return nil }))
	require.NoError(t, err)

	v := decide(t, a, Event{ID: eventID, EventType: "card.created", BucketID: servedProj, RecordingID: recordingID, CreatorID: operatorID})
	assert.Equal(t, StateBlocked, v.State)
	assert.Equal(t, ReasonReadFailed, v.Reason)
}

func TestAVerdictCarriesTheRevisionItWasDecidedFrom(t *testing.T) {
	f := newFakeReads()
	v := decide(t, newAdmitter(t, basePolicy(), f), Event{ID: eventID, EventType: "card.moved", BucketID: servedProj, RecordingID: recordingID, CreatorID: operatorID, Revision: 4})
	assert.EqualValues(t, 4, v.Revision)
}

func TestAThrottledReadWaitsAsLongAsTheServerAsks(t *testing.T) {
	f := newFakeReads()
	throttled := &basecamp.Error{Code: basecamp.CodeRateLimit, Message: "slow down", HTTPStatus: 429, Retryable: true, RetryAfter: 60}
	f.summaryErrs = []error{throttled, throttled}
	f.summaries[recordingID] = summaryWith(recordingID, servedProj, "Kanban::Card", operatorID, mentionOf(t, agentID))
	var waits []time.Duration
	a, err := NewAdmitter(basePolicy(), f.reads(), WithSleep(func(_ context.Context, d time.Duration) error {
		waits = append(waits, d)
		return nil
	}))
	require.NoError(t, err)

	v := decide(t, a, Event{ID: eventID, EventType: "card.created", BucketID: servedProj, RecordingID: recordingID, CreatorID: operatorID})
	assert.Equal(t, StateAdmitted, v.State)
	require.Len(t, waits, 2)
	for _, w := range waits {
		assert.GreaterOrEqual(t, w, 60*time.Second, "a 429's Retry-After is the floor of the backoff")
	}
}

func TestAThrottleLongerThanTheBudgetIsHeldUntilTheDeadline(t *testing.T) {
	f := newFakeReads()
	f.summaryErrs = []error{&basecamp.Error{Code: basecamp.CodeRateLimit, HTTPStatus: 429, Retryable: true, RetryAfter: 3600}}
	var waited bool
	a, err := NewAdmitter(basePolicy(), f.reads(), WithClock(func() time.Time { return testNow }),
		WithSleep(func(context.Context, time.Duration) error { waited = true; return nil }))
	require.NoError(t, err)

	v := decide(t, a, Event{ID: eventID, EventType: "card.created", BucketID: servedProj, RecordingID: recordingID, CreatorID: operatorID})
	assert.Equal(t, StateBlocked, v.State)
	assert.Equal(t, ReasonThrottled, v.Reason)
	assert.Equal(t, testNow.Add(time.Hour), v.RetryAt)
	assert.False(t, waited, "an hour is the blocked schedule's to wait, not a fetcher's")
	assert.Equal(t, 1, f.summaryCalls)

	next, ok := NextBlockedRetry(v.Reason, testNow, testNow, v.RetryAt)
	require.True(t, ok)
	assert.Equal(t, testNow.Add(time.Hour), next, "never asked again before the server allows")
}

func TestTheThrottleBudgetIsSharedAcrossADecisionsReads(t *testing.T) {
	// Two minutes in place, in total: the summary read spends ninety seconds,
	// so the subscription read's ninety cannot be waited for.
	throttle := func() error {
		return &basecamp.Error{Code: basecamp.CodeRateLimit, HTTPStatus: 429, Retryable: true, RetryAfter: 90}
	}
	f := newFakeReads()
	f.summaryErrs = []error{throttle()}
	f.summaries[recordingID] = summaryWith(recordingID, servedProj, "Kanban::Card", operatorID, "<div>done</div>")
	f.subErr = throttle()
	var waits []time.Duration
	a, err := NewAdmitter(basePolicy(), f.reads(), WithClock(func() time.Time { return testNow }),
		WithSleep(func(_ context.Context, d time.Duration) error { waits = append(waits, d); return nil }))
	require.NoError(t, err)

	v := decide(t, a, Event{ID: eventID, EventType: "card.completed", BucketID: servedProj, RecordingID: recordingID, CreatorID: operatorID})
	assert.Equal(t, StateBlocked, v.State)
	assert.Equal(t, ReasonThrottled, v.Reason)
	assert.Equal(t, []time.Duration{90 * time.Second}, waits)
	assert.Equal(t, testNow.Add(90*time.Second), v.RetryAt)
}

func TestAThrottleOnTheLastAttemptIsHeldNotFailed(t *testing.T) {
	f := newFakeReads()
	for range DefaultReadAttempts {
		f.summaryErrs = append(f.summaryErrs, &basecamp.Error{Code: basecamp.CodeRateLimit, HTTPStatus: 429, Retryable: true, RetryAfter: 1})
	}
	a, err := NewAdmitter(basePolicy(), f.reads(), WithClock(func() time.Time { return testNow }),
		WithSleep(func(context.Context, time.Duration) error { return nil }))
	require.NoError(t, err)

	v := decide(t, a, Event{ID: eventID, EventType: "card.created", BucketID: servedProj, RecordingID: recordingID, CreatorID: operatorID})
	assert.Equal(t, ReasonThrottled, v.Reason)
	assert.Equal(t, testNow.Add(time.Second), v.RetryAt)
	assert.Equal(t, DefaultReadAttempts, f.summaryCalls)
}

func TestAThrottledMembershipReadIsHeld(t *testing.T) {
	p := basePolicy()
	p.Trust = Trust{Mode: TrustProject, OperatorID: operatorID}
	f := newFakeReads()
	f.memberErr = &basecamp.Error{Code: basecamp.CodeRateLimit, HTTPStatus: 429, Retryable: true, RetryAfter: 600}
	a, err := NewAdmitter(p, f.reads(), WithClock(func() time.Time { return testNow }))
	require.NoError(t, err)

	v := decide(t, a, Event{ID: eventID, EventType: "card.created", BucketID: servedProj, RecordingID: recordingID, CreatorID: memberID})
	assert.Equal(t, StateBlocked, v.State)
	assert.Equal(t, ReasonThrottled, v.Reason)
	assert.Equal(t, testNow.Add(10*time.Minute), v.RetryAt)
}

func TestMembershipIsAskedAsOfWhenTheEventWasSeen(t *testing.T) {
	p := basePolicy()
	p.Trust = Trust{Mode: TrustProject, OperatorID: operatorID}
	seen := testNow.Add(-time.Hour)
	f := newFakeReads()
	f.summaries[recordingID] = summaryWith(recordingID, servedProj, "Todo", memberID, mentionOf(t, agentID))
	f.members[servedProj] = map[int64]bool{memberID: true}

	ev := Event{ID: eventID, EventType: "todo.created", BucketID: servedProj, RecordingID: recordingID, CreatorID: memberID, SeenAt: seen}
	decide(t, newAdmitter(t, p, f), ev)
	require.Len(t, f.memberAsOf, 1)
	assert.Equal(t, seen, f.memberAsOf[0], "the performer's membership, as of the event")

	// An author distinct from the performer is asked as of the event too.
	g := newFakeReads()
	g.summaries[recordingID] = summaryWith(recordingID, servedProj, "Todo", memberID, mentionOf(t, agentID))
	g.members[servedProj] = map[int64]bool{memberID: true}
	moved := ev
	moved.CreatorID = operatorID
	decide(t, newAdmitter(t, p, g), moved)
	require.Len(t, g.memberAsOf, 1)
	assert.Equal(t, seen, g.memberAsOf[0], "the author's membership, as of the event")

	// Unknown seen time: the time admission started, never the zero time,
	// which every cached listing would satisfy.
	h := newFakeReads()
	h.summaries[recordingID] = summaryWith(recordingID, servedProj, "Todo", memberID, mentionOf(t, agentID))
	h.members[servedProj] = map[int64]bool{memberID: true}
	before := time.Now()
	unknown := ev
	unknown.SeenAt = time.Time{}
	decide(t, newAdmitter(t, p, h), unknown)
	require.Len(t, h.memberAsOf, 1)
	assert.False(t, h.memberAsOf[0].Before(before))
}

// Copilot on #765: admission reads the served projects at each decision, not
// once when the connector started.
//
// The dispatcher's reader already re-read the file, so serving a project while the
// connector runs used to change only half the answer: admission went on
// deciding against the startup policy. Unserving one left events admitted and
// then silently unstarted — no work and no holding reply, so the person who
// mentioned the agent got nothing. Serving one left events blocked no_route,
// and the holding reply's own remedy ("a person can run it with redispatch")
// could not work, because the redispatch re-ran admission against the same
// stale policy.
func TestAdmissionReadsTheServedProjectsAsTheyAreNow(t *testing.T) {
	live := map[int64]Project{servedProj: {Class: "internal"}}
	f := newFakeReads()
	f.summaries[recordingID] = summaryWith(recordingID, servedProj, "Kanban::Card", operatorID, mentionOf(t, agentID))
	a := newAdmitter(t, basePolicy(), f, WithServed(func() (map[int64]Project, error) { return live, nil }))

	ev := Event{ID: eventID, EventType: "card.created", BucketID: servedProj, RecordingID: recordingID, CreatorID: operatorID}
	v := decide(t, a, ev)
	require.Equal(t, StateAdmitted, v.State)
	assert.True(t, v.Served)
	assert.Equal(t, "internal", v.Class)

	// The operator stops serving it. The next event is answered, not
	// swallowed: blocked no_route is what the holding reply is written for.
	delete(live, servedProj)
	f.summaries[recordingID] = summaryWith(recordingID, servedProj, "Kanban::Card", operatorID, mentionOf(t, agentID))
	v = decide(t, a, Event{ID: eventID + 1, EventType: "card.created", BucketID: servedProj, RecordingID: recordingID, CreatorID: operatorID})
	assert.Equal(t, StateBlocked, v.State)
	assert.Equal(t, ReasonNoRoute, v.Reason)
	assert.False(t, v.Served)

	// And serving it again takes effect without a restart, which is what
	// makes the holding reply's redispatch a real remedy.
	live[servedProj] = Project{Class: "client-work"}
	f.summaries[recordingID] = summaryWith(recordingID, servedProj, "Kanban::Card", operatorID, mentionOf(t, agentID))
	v = decide(t, a, Event{ID: eventID + 2, EventType: "card.created", BucketID: servedProj, RecordingID: recordingID, CreatorID: operatorID})
	assert.Equal(t, StateAdmitted, v.State)
	assert.Equal(t, "client-work", v.Class, "and the entry read is the live one, not the startup copy")
}

// A trigger the gate only admits in a served project is discarded there once
// the project stops being served, and is not answered: only mentioned and
// assigned get a holding reply.
func TestTheGateReadsTheLiveServedSetToo(t *testing.T) {
	live := map[int64]Project{servedProj: {}}
	f := newFakeReads()
	summary := summaryWith(recordingID, servedProj, "Todo", operatorID, "<div>ship it</div>")
	summary.Assignees = []basecamp.Person{{ID: agentID}}
	f.summaries[recordingID] = summary
	a := newAdmitter(t, basePolicy(), f, WithServed(func() (map[int64]Project, error) { return live, nil }))

	delete(live, servedProj)
	v := decide(t, a, Event{ID: eventID, EventType: "card.completed", BucketID: servedProj, RecordingID: recordingID, CreatorID: operatorID})
	assert.Equal(t, StateDiscarded, v.State)
	assert.Equal(t, ReasonNoRoute, v.Reason)
}

// Copilot on #765: an unreadable connect.json is not "the operator serves no
// projects", and must not be answered as if it were.
//
// The served set feeds admission now, so a parse, permission or read failure
// that came back as an empty map would make every trusted mention
// blocked(no_route)
// and post the public holding reply — telling the person on the card that
// their project is not served, when the project is there and the file is
// what is broken. no_route also has no timed retry, so repairing the file
// would not reconsider those records — where config_unreadable is retried on
// a timer with no window at all, so it does.
func TestAnUnreadableConfigIsHeldAsOneRatherThanAnsweredAsUnserved(t *testing.T) {
	broken := errors.New("connect.json cannot be read")
	fail := true
	f := newFakeReads()
	f.summaries[recordingID] = summaryWith(recordingID, servedProj, "Kanban::Card", operatorID, mentionOf(t, agentID))
	a := newAdmitter(t, basePolicy(), f, WithServed(func() (map[int64]Project, error) {
		if fail {
			return nil, broken
		}
		return map[int64]Project{servedProj: {Class: "internal"}}, nil
	}))

	ev := Event{ID: eventID, EventType: "card.created", BucketID: servedProj, RecordingID: recordingID, CreatorID: operatorID}
	v := decide(t, a, ev)
	assert.Equal(t, StateBlocked, v.State)
	assert.Equal(t, ReasonConfigUnreadable, v.Reason, "not no_route: nothing read the file, so nothing can say the project is unserved")
	assert.False(t, v.Served)

	// It comes round on its own, every ten minutes, for as long as the file
	// is unreadable. The window the other blocked reasons stop at is right
	// for a server that has failed for a day; it is wrong for a local file,
	// where an operator away for a week is ordinary and giving up would
	// strand the work silently.
	blockedAt := time.Date(2026, 9, 18, 12, 0, 0, 0, time.UTC)
	next, retried := NextBlockedRetry(ReasonConfigUnreadable, blockedAt, blockedAt, time.Time{})
	require.True(t, retried, "the sweep re-offers this one without anybody asking")
	assert.Equal(t, blockedAt.Add(BlockedRetryInterval), next)
	_, retried = NextBlockedRetry(ReasonConfigUnreadable, blockedAt, blockedAt.Add(8*24*time.Hour), time.Time{})
	assert.True(t, retried, "a week of it is an operator on holiday, not a verdict")

	// And once the file is readable the record decides normally.
	fail = false
	f.summaries[recordingID] = summaryWith(recordingID, servedProj, "Kanban::Card", operatorID, mentionOf(t, agentID))
	v = decide(t, a, Event{ID: eventID + 1, EventType: "card.created", BucketID: servedProj, RecordingID: recordingID, CreatorID: operatorID})
	assert.Equal(t, StateAdmitted, v.State)
}

// A trigger the gate only admits in a served project is held too, not
// discarded: throwing the work away over a file nobody could read is the one
// outcome that cannot be undone by fixing the file.
func TestAnUnreadableConfigHoldsWhatTheGateWouldHaveDiscarded(t *testing.T) {
	f := newFakeReads()
	summary := summaryWith(recordingID, servedProj, "Todo", operatorID, "<div>ship it</div>")
	summary.Assignees = []basecamp.Person{{ID: agentID}}
	f.summaries[recordingID] = summary
	a := newAdmitter(t, basePolicy(), f, WithServed(func() (map[int64]Project, error) {
		return nil, errors.New("connect.json cannot be read")
	}))

	v := decide(t, a, Event{ID: eventID, EventType: "card.completed", BucketID: servedProj, RecordingID: recordingID, CreatorID: operatorID})
	assert.Equal(t, StateBlocked, v.State)
	assert.Equal(t, ReasonConfigUnreadable, v.Reason)
}

// Copilot on #765: one verdict, one configuration. match used to read the
// served map again after the admission reads, so a setting changed in that
// window could admit the event on the new entry and stamp it with the old
// entry's class.
func TestAVerdictIsBuiltFromOneSnapshotOfTheServedProjects(t *testing.T) {
	reads := 0
	f := newFakeReads()
	summary := summaryWith(recordingID, watchedProj, "Todo", operatorID, "<div>ship it</div>")
	f.summaries[recordingID] = summary
	a := newAdmitter(t, basePolicy(), f, WithServed(func() (map[int64]Project, error) {
		reads++
		// A different answer every time it is asked: a decision that reads
		// twice cannot help but mix them.
		if reads == 1 {
			return map[int64]Project{watchedProj: {Class: "first", WatchCompletions: true}}, nil
		}
		return map[int64]Project{watchedProj: {Class: "second", WatchCompletions: true}}, nil
	}))

	v := decide(t, a, Event{ID: eventID, EventType: "card.completed", BucketID: watchedProj, RecordingID: recordingID, CreatorID: operatorID})
	require.Equal(t, StateAdmitted, v.State)
	assert.Equal(t, 1, reads, "the served projects are read once per decision, then passed down")
	assert.Equal(t, "first", v.Class, "and the class is the snapshot the rest of the verdict was decided from")
}

// Copilot on #765: an unreadable connect.json must not permanently discard a
// subscribed comment, which is the one outcome repairing the file cannot
// reverse.
//
// comment.created admits under two rules: mentioned, which needs no served
// project, and subscribed, which does. With the list unreadable the gate
// keeps mentioned and drops subscribed, so the gate does not discard — and
// match then finds no mention and returns not_addressed, terminally, before
// anything notices the configuration could not be read. The hold has to come
// before that return, not after it.
func TestAnUnreadableConfigDoesNotDiscardASubscribedComment(t *testing.T) {
	f := newFakeReads()
	// A comment on a recording the agent is subscribed to, mentioning nobody.
	summary := summaryWith(recordingID, servedProj, "Comment", operatorID, "<div>a thought</div>")
	summary.Parent = &basecamp.Parent{ID: recordingID + 1}
	f.summaries[recordingID] = summary
	f.subscriptions[recordingID+1] = true

	ev := Event{ID: eventID, EventType: "comment.created", BucketID: servedProj, RecordingID: recordingID, CreatorID: operatorID}

	// Readable and served, the same event is admitted as subscribed: this is
	// work that would have run.
	served := newAdmitter(t, basePolicy(), f, WithServed(func() (map[int64]Project, error) {
		return map[int64]Project{servedProj: {}}, nil
	}))
	v := decide(t, served, ev)
	require.Equal(t, StateAdmitted, v.State, "reason %q", v.Reason)
	assert.Equal(t, TriggerSubscribed, v.Trigger)

	// Unreadable, it is held — not discarded not_addressed, which no repair
	// of the file could undo.
	unknown := newAdmitter(t, basePolicy(), f, WithServed(func() (map[int64]Project, error) {
		return nil, errors.New("connect.json cannot be read")
	}))
	v = decide(t, unknown, ev)
	assert.Equal(t, StateBlocked, v.State)
	assert.Equal(t, ReasonConfigUnreadable, v.Reason)
	assert.NotEqual(t, ReasonNotAddressed, v.Reason, "a discard here is unrecoverable")
}

// An admitted snapshot names the project and, when they wrote the recording,
// the requester: what the handoff gives the session instead of a lookup.
func TestTheSnapshotNamesTheProjectAndARequesterWhoWroteIt(t *testing.T) {
	admit := func(t *testing.T, writer int64) *Snapshot {
		t.Helper()
		f := newFakeReads()
		s := summaryWith(recordingID, servedProj, "Message", writer, "<div>please look "+mentionOf(t, agentID)+"</div>")
		s.Bucket.Name = "BC5 Calendar"
		s.Creator.Name = "The writer"
		f.summaries[recordingID] = s
		v := decide(t, newAdmitter(t, basePolicy(), f), Event{
			ID: eventID, EventType: "message.created", BucketID: servedProj, RecordingID: recordingID, CreatorID: operatorID,
		})
		require.Equal(t, StateAdmitted, v.State, "reason %q", v.Reason)
		require.NotNil(t, v.Snapshot)
		return v.Snapshot
	}

	snap := admit(t, operatorID)
	assert.Equal(t, "BC5 Calendar", snap.ProjectName)
	assert.Equal(t, "The writer", snap.RequesterName)

	// The operator assigning a card someone else wrote: the requester is the
	// operator, and the name on the card is the writer's, so none is given.
	f := newFakeReads()
	card := summaryWith(recordingID, servedProj, "Kanban::Card", strangerID, "<div>a card</div>")
	card.Bucket.Name = "BC5 Calendar"
	card.Creator.Name = "Someone else"
	card.Assignees = []basecamp.Person{{ID: agentID}}
	f.summaries[recordingID] = card
	f.assignments[eventID] = []int64{agentID}
	v := decide(t, newAdmitter(t, basePolicy(), f), Event{
		ID: eventID, EventType: "card.assignment_changed", BucketID: servedProj, RecordingID: recordingID, CreatorID: operatorID,
	})
	require.Equal(t, StateAdmitted, v.State, "reason %q", v.Reason)
	assert.Equal(t, "BC5 Calendar", v.Snapshot.ProjectName)
	assert.Empty(t, v.Snapshot.RequesterName, "the card's writer isn't the requester")
}
