package gui

import (
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"github.com/YuanZhe-99/Kyokai/internal/localapi"
	L "github.com/YuanZhe-99/Kyokai/locales"
)

// view is an AI session's pane (doc/en-us/gui.md, "AI sessions"): a new
// session's box centred under what the AI should do there, with
// suggestions and the recent tasks; else the conversation, and the box
// under it.
func (t *aiTab) view() {
	t.ensureSigs()
	t.app.ensureSigs()
	if t.device == "" {
		t.app.ensureAILoaded()
	}
	ui.Column().Key("ai-"+t.id).Style(style.Width(style.Fill), style.Height(style.Fill), style.Background(style.Palette.Background)).Children(func() {
		phase := func() int {
			t.rev.Get()
			t.app.uiRev.Get()
			t.app.prefsRev.Get()
			rec, ok := t.app.aiRecord(t.id)
			if !ok {
				return 0
			}
			if rec.Task == 0 && t.starting == "" {
				return 1
			}
			return 2
		}
		ui.DynamicOn(phase, func(p int) {
			switch p {
			case 1:
				t.newView()
			case 2:
				ui.ScrollView().Key("ai-conv-"+t.id).Style(style.Grow(1), style.Width(style.Fill), style.MinHeight(0), style.Padding(20, 24, 0, 24), style.Align(style.Center)).Children(func() {
					ui.Column().Style(style.Width(style.Fill), style.MaxWidth(aiColumnW), style.Gap(16), style.Padding(0, 0, 12, 0)).Children(func() {
						ui.Dynamic(func() {
							t.rev.Get()
							t.app.uiRev.Get()
							t.app.statusRev.Get()
							t.app.prefsRev.Get()
							rec, ok := t.app.aiRecord(t.id)
							if !ok {
								return
							}
							t.conversation(rec, t.state(rec))
						})
					})
				})
				ui.Column().Key("ai-foot-"+t.id).Style(style.Width(style.Fill), style.NoShrink(true), style.Padding(12, 24, 16, 24), style.Align(style.Center)).Children(func() {
					ui.Column().Style(style.Width(style.Fill), style.MaxWidth(aiColumnW), style.Gap(6)).Children(func() { t.box() })
				})
			}
		})
	})
}

// newView is a new session: the AI's mark, what it should do on the
// device and how it works there, the box, three suggestions that fill it,
// and the recent tasks — this computer's and those of the devices it
// reached (recentAI) — centred in the pane.
func (t *aiTab) newView() {
	a := t.app
	sc := ui.ScrollView().Key("ai-new-"+t.id).Style(style.Width(style.Fill), style.Height(style.Fill), style.Padding(0, 24, 24, 24))
	scSize := sc.Size()
	sc.Children(func() {
		ui.Column().Style(
			style.Width(style.Fill),
			style.MinHeight(func() float32 { return max(scSize.Get().Height-24, 0) }),
			style.Justify(style.Center), style.Align(style.Center),
		).Children(func() {
			ui.Column().Style(style.Width(style.Fill), style.MaxWidth(aiNewW)).Children(func() {
				ui.Column().Style(style.Width(style.Fill), style.Gap(6), style.Align(style.Center)).Children(func() {
					ui.Box().Style(style.Width(aiMarkSize), style.Height(aiMarkSize), style.Radius(aiMarkSize/2), style.Align(style.Center), style.Justify(style.Center), style.Margin(0, 0, 8, 0), style.Background(style.Palette.Accent.Alpha(0.12))).Children(func() {
						ui.Icon(navAI).Style(style.FontSize(sizeAIAsk), style.TextColor(style.Palette.Accent))
					})
					ui.Text(func() string {
						t.rev.Get()
						a.uiRev.Get()
						if t.device != "" {
							return L.AIAskThere(t.where())
						}
						return L.AIAskHere()
					}).Style(style.FontSize(sizeAIAsk), style.FontWeight(600), style.TextAlign(style.Center))
					ui.Text(func() string {
						t.rev.Get()
						a.uiRev.Get()
						if t.device != "" {
							return L.AIAskThereAbout(t.where())
						}
						return L.AIAskHereAbout()
					}).Style(style.TextColor(style.Palette.TextMuted), style.TextAlign(style.Center))
				})
				ui.Column().Style(style.Width(style.Fill), style.Gap(6), style.Margin(22, 0, 0, 0)).Children(func() { t.box() })
				ui.Row().Key("ai-suggest-"+t.id).Style(style.Width(style.Fill), style.Gap(8), style.Wrap(true), style.Justify(style.Center), style.Margin(18, 0, 0, 0)).Children(func() {
					for i, sg := range []struct {
						icon *ui.SVG
						text string
					}{{rowFolder, L.AISuggestOne()}, {aiImage, L.AISuggestTwo()}, {aiPrinter, L.AISuggestThree()}} {
						aiSuggestion("ai-suggest-"+t.id+"-"+strconv.Itoa(i), sg.icon, sg.text, func() {
							t.setDraft(sg.text)
						})
					}
				})
				ui.Dynamic(func() {
					t.rev.Get()
					a.uiRev.Get()
					a.prefsRev.Get()
					a.mu.Lock()
					recent := recentAI(a.prefs.AISessions, a.ai.tasks, aiRecentShown)
					a.mu.Unlock()
					if len(recent) == 0 {
						return
					}
					ui.Text(L.AIRecentTitle()).Style(style.FontSize(sizeSmall), style.FontWeight(600), style.TextColor(style.Palette.TextMuted), style.Margin(30, 10, 6, 10))
					for _, r := range recent {
						t.recentRow(r, func() {
							if r.id != "" {
								a.openAISession(r.device, "", r.id, nil, zoneMiddle)
							} else {
								a.openAITask(r.device, r.task, r.title)
							}
						})
					}
				})
			})
		})
	})
}

// aiSuggestion is a suggestion under a new session's box: its icon and its
// words.
func aiSuggestion(key string, icon *ui.SVG, text string, onClick func()) {
	c := ui.Current()
	b := ui.ButtonBase().Key(key).Style(
		style.Height(aiSuggestH), style.Padding(0, 12), style.Radius(10),
		style.BorderWidth(1), style.BorderColor(style.Palette.Border),
		style.Background(func() style.Color { return aiRaised(c.Theme()) }),
		style.Hover(style.Background(style.Palette.SurfaceHover)),
	).Label(text).OnClick(onClick)
	b.Children(func() {
		ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
			ui.Icon(icon).Style(style.FontSize(statusIconSize), style.TextColor(style.Palette.TextMuted))
			ui.Text(text).Style(style.FontSize(sizeSmall), style.SingleLine(true))
		})
	})
}

// recentRow is a recent task: its title, where it ran, and its state —
// waiting for you as a pill, else in a word with when.
func (t *aiTab) recentRow(r aiRecent, onClick func()) {
	b := ui.ButtonBase().Key("ai-recent-"+t.id+"-"+r.device+"-"+strconv.FormatUint(r.task, 10)).Style(
		style.Height(aiRecentH), style.Width(style.Fill), style.Padding(0, 10), style.Radius(9),
		style.Hover(style.Background(style.Palette.SurfaceHover)),
	).Label(r.title).OnClick(onClick)
	where := L.PickThisComputer()
	if r.device != "" {
		where = t.app.deviceName(r.device)
	}
	b.Children(func() {
		ui.Row().Style(style.Width(style.Fill), style.Gap(12), style.Align(style.Center)).Children(func() {
			ui.Icon(navAI).Style(style.FontSize(navIconSize), style.TextColor(style.Palette.TextMuted))
			ui.Text(r.title).Style(style.SingleLine(true), style.Grow(1), style.MinWidth(0))
			ui.Text(where).Style(style.FontSize(sizeSmall), style.TextColor(style.Palette.TextMuted), style.SingleLine(true), style.Width(aiRecentWhereW))
			ui.Row().Style(style.Width(aiRecentStateW), style.Justify(style.End)).Children(func() {
				if r.state == "approval" {
					statePill(L.AIWaitingForYou(), style.Palette.Warning)
					return
				}
				ui.Text(aiStateWord(r.state)+" · "+aiWhen(r.at, time.Now())).Style(style.FontSize(sizeSmall), style.TextColor(style.Palette.TextMuted), style.SingleLine(true))
			})
		})
	})
}

// conversation is the session's task: your instruction, the model's steps
// in groups between the replies sent here — each group folding to its
// count —, the model's text, what it is doing, a step waiting for your OK,
// and how it ended. It follows its end as it grows.
func (t *aiTab) conversation(rec AIRecord, s aiPaneState) {
	c := ui.Current()
	th := c.Theme()
	task := s.task
	if task == nil {
		// Its first instruction is on its way, or the device moved on (a
		// host shows its newest task only; this computer forgot it on a
		// restart): what is kept of it.
		aiBubble("ai-you-"+t.id, rec.Title)
		if t.starting != "" {
			ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
				busyMark(L.AIStarting(), busySize)
				ui.Text(L.AIStarting()).Style(style.FontSize(sizeSmall), style.TextColor(style.Palette.TextMuted))
			})
			return
		}
		ui.Text(aiStateWord(rec.State)+" · "+aiWhen(rec.Updated, time.Now())).Style(style.FontSize(sizeSmall), style.TextColor(style.Palette.TextMuted))
		return
	}
	aiBubble("ai-you-"+t.id, task.Instruction)
	if task.Origin != "" && t.device == "" {
		ui.Text(L.AITaskFrom(groupDigits(task.Origin))).Style(style.FontSize(sizeSmall), style.TextColor(style.Palette.TextMuted))
	}
	steps := task.Steps[max(len(task.Steps)-aiStepsListed, 0):]
	start := 0
	// Each reply follows the answer it was sent to; the task's text is shown
	// last only once it is a new answer, not that one again.
	for i, r := range t.sent {
		end := start
		for end < len(steps) && steps[end].At <= r.after {
			end++
		}
		t.stepsGroup(i, steps[start:end])
		if r.answer != "" {
			ui.Text(r.answer).Key("ai-answer-" + t.id + "-" + strconv.Itoa(i)).Selectable().Style(style.Width(style.Fill))
		}
		aiBubble("ai-reply-"+t.id+"-"+strconv.Itoa(i), r.text)
		start = end
	}
	t.stepsGroup(len(t.sent), steps[start:])
	if task.Text != "" && (len(t.sent) == 0 || task.Text != t.sent[len(t.sent)-1].answer) {
		ui.Text(task.Text).Selectable().Style(style.Width(style.Fill))
	}
	if n := len(task.Progress); n > 0 && task.State == "running" {
		ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
			busyMark(task.Progress[n-1], busySize)
			ui.Text(task.Progress[n-1]).Style(style.FontSize(sizeSmall), style.TextColor(style.Palette.TextMuted))
		})
	}
	if task.Approval != nil {
		t.approval(task, s.approve)
	}
	end := ui.Row().Key("ai-state-"+t.id).Style(style.Gap(8), style.Align(style.Center))
	end.Children(func() {
		word, col := aiStateLabel(task), style.Palette.TextMuted
		switch task.State {
		case "approval":
			return // the step waiting says it
		case "running":
			if len(task.Progress) > 0 {
				return // the note says it
			}
			busyMark(word, busySize)
		case "done":
			col = style.Palette.Success
		case "failed":
			col = style.Palette.Danger
		case "paused":
			col = style.Palette.Warning
		}
		ui.Text(word).Style(style.FontSize(sizeSmall), style.FontWeight(600), style.TextColor(textTone(th, col)))
		if task.Model != "" {
			model := friendlyModelName(task.Model, "", "")
			if t.device == "" {
				model = aiTaskModel(s.settings, task)
			}
			ui.Text(model).Style(style.FontSize(sizeSmall), style.TextColor(style.Palette.TextMuted), style.SingleLine(true), style.MinWidth(0))
		}
	})
	if task.Error != "" {
		ui.Text(task.Error).Style(style.FontSize(sizeSmall), style.TextColor(style.Palette.TextMuted)).Selectable()
	}
	if task.Note != "" && task.State == "paused" {
		ui.Text(L.AIBesideNote()).Style(style.FontSize(sizeSmall), style.TextColor(textTone(th, style.Palette.Warning)))
	}
	if len(task.Outside) > 0 {
		ui.Text(L.AIOutsideChanged(strings.Join(task.Outside, "\n"))).Style(style.FontSize(sizeSmall), style.TextColor(textTone(th, style.Palette.Warning))).Selectable()
	}
	if seen := strconv.Itoa(len(task.Steps)) + task.State + strconv.Itoa(len(t.sent)); seen != t.seen {
		t.seen = seen
		end.ScrollIntoView(ui.ScrollIntoViewOptions{})
	}
}

// aiBubble is a message of yours in the conversation: on the right, on the
// pane's quiet face.
func aiBubble(key, text string) {
	c := ui.Current()
	th := c.Theme()
	ui.Row().Key(key).Style(style.Width(style.Fill)).Children(func() {
		ui.Box().Style(style.Grow(1))
		ui.Text(text).Selectable().Style(style.MaxWidth(aiBubbleMaxW), style.Padding(10, 14), style.Radius(aiBubbleRadius), style.Background(tileBackground(th)))
	})
}

// stepsGroup is the steps between two of your messages: a header with
// their count, which folds them away, then each step (aiStepRow).
func (t *aiTab) stepsGroup(i int, steps []localapi.AIStep) {
	if len(steps) == 0 {
		return
	}

	key := "ai-steps-" + t.id + "-" + strconv.Itoa(i)
	folded := t.folded[i]
	ui.Column().Key(key).Style(style.Width(style.Fill), style.Gap(2), style.Padding(4, 0, 0, 2), style.Align(style.Start)).Children(func() {
		count := L.AIStepsCount(len(steps))
		head := ui.ButtonBase().Key(key+"-head").Style(
			style.Padding(2, 6, 2, 2), style.Radius(6), style.Margin(0, 0, 4, 0),
			style.Hover(style.Background(style.Palette.SurfaceHover)),
		).Label(count)
		icon := aiChevron
		if folded {
			icon = aiChevronRight
		}
		head.Children(func() {
			ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
				ui.Icon(icon).Style(style.FontSize(statusIconSize), style.TextColor(style.Palette.TextMuted))
				ui.Text(count).Style(style.FontSize(sizeSmall), style.FontWeight(500), style.TextColor(style.Palette.TextMuted))
			})
		})
		head.OnClick(func() {
			if t.folded == nil {
				t.folded = map[int]bool{}
			}
			t.folded[i] = !folded
			t.bump()
		})
		if folded {
			return
		}
		for j, st := range steps {
			aiStepRow(key+"-"+strconv.Itoa(j), st)
		}
	})
}

// aiStepRow is one of a task's steps: a round mark of what became of it
// (done, did not run as asked, left out), what it did in words, what became
// of it when not done as asked, and when.
func aiStepRow(key string, st localapi.AIStep) {
	mark, col := rowCheck, style.Palette.Success
	switch st.Outcome {
	case "ok":
	case "failed", "declined":
		mark, col = paneClose, style.Palette.Warning
	default:
		mark, col = aiDash, style.Palette.TextMuted
	}
	ui.Row().Key(key).Style(style.Width(style.Fill), style.MinHeight(aiStepRowH), style.Gap(10), style.Align(style.Center)).Children(func() {
		ui.Box().Style(style.Width(aiStepMark), style.Height(aiStepMark), style.NoShrink(true), style.Radius(aiStepMark/2), style.Align(style.Center), style.Justify(style.Center), style.Background(col.Alpha(0.15))).Children(func() {
			ui.Icon(mark).Style(style.FontSize(aiStepGlyph), style.TextColor(col))
		})
		ui.Text(describeAction(st.Action)).Style(style.Grow(1), style.MinWidth(0))
		if o := outcomeLabel(st.Outcome); o != "" {
			ui.Text(o).Style(style.FontSize(sizeSmall), toneTextColor(style.Palette.Warning), style.NoShrink(true))
		}
		if st.At > 0 {
			ui.Text(time.Unix(st.At, 0).Local().Format("15:04")).Style(style.FontSize(sizeSmall), style.FontFeatures("tnum"), style.TextColor(style.Palette.TextMuted), style.NoShrink(true))
		}
	})
}

// approval is the step waiting for an OK, inline: what it would do, the
// provider's notes, Allow and Deny and that moving the mouse there pauses
// the AI at once — or, where approvals are the host user's, that they
// decide.
func (t *aiTab) approval(task *localapi.AITask, may bool) {
	c := ui.Current()
	th := c.Theme()
	key := "ai-approve-" + t.id
	ui.Column().Key(key).Style(style.Width(style.Fill), style.Gap(6), style.Padding(14, 16), style.Radius(aiCardRadius), style.BorderWidth(1), style.BorderColor(style.Palette.Accent), style.Background(style.Palette.Accent.Alpha(0.10))).Children(func() {
		ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
			ui.Icon(aiShield).Style(style.FontSize(navIconSize), style.TextColor(style.Palette.Accent))
			ui.Text(L.AIApprovalTitle()).Style(style.FontWeight(600))
		})
		ui.Text(describeAction(task.Approval.Action))
		if why := aiWhy(task.Approval.Class); why != "" {
			ui.Text(why).Style(style.FontSize(sizeSmall), style.TextColor(style.Palette.TextMuted))
		}
		if len(task.Approval.Flagged) > 0 {
			ui.Text(L.AIApprovalFlagged()).Style(style.FontSize(sizeSmall), style.TextColor(textTone(th, style.Palette.Warning)))
			for i, f := range task.Approval.Flagged {
				ui.Text(f).Key(key + "-f" + strconv.Itoa(i)).Style(style.FontSize(sizeSmall)).Selectable()
			}
		}
		ui.Row().Style(style.Width(style.Fill), style.Gap(8), style.Align(style.Center), style.Margin(6, 0, 0, 0)).Children(func() {
			if !may {
				ui.Text(L.ViewerAIHostApproves()).Style(style.FontSize(sizeSmall), style.TextColor(style.Palette.TextMuted))
				return
			}
			ui.PrimaryButton(L.ActionAllow()).Key(key + "-allow").OnClick(func() {
				t.decide(task.ID, true)
			})
			ui.Button(L.ActionDeny()).Key(key + "-deny").OnClick(func() {
				t.decide(task.ID, false)
			})
			note := L.AIApprovalNoteHere()
			if t.device != "" {
				note = L.AIApprovalNoteThere(t.where())
			}
			ui.Text(note).Style(style.FontSize(sizeSmall), style.TextColor(style.Palette.TextMuted), style.Margin(0, 0, 0, 6), style.MinWidth(0))
		})
	})
}

// boxMode is what the prompt box does: start a task, continue the one
// that is done, or nothing while the task works.
type boxMode int

const (
	boxStart boxMode = iota
	boxReply
	boxWorking
)

// boxSnapshot computes the prompt box's current mode, pane state, and hint.
func (t *aiTab) boxSnapshot() (rec AIRecord, s aiPaneState, mode boxMode, busy, canSend bool, extText, hint, pref string) {
	a := t.app
	rec, _ = a.aiRecord(t.id)
	s = t.state(rec)
	mode = boxStart
	switch {
	case s.task != nil && !aiFinished(s.task.State):
		mode = boxWorking
	case s.task != nil && s.task.State == "done":
		mode = boxReply
	}
	if t.starting != "" {
		mode = boxWorking
	}
	busy = mode == boxStart && s.other != nil
	extText, hint = s.draft, L.AIPromptHint()
	switch {
	case mode == boxReply:
		extText, hint = t.reply, L.AIReplyHint()
	case mode == boxWorking:
		extText, hint = "", L.AIWorkingHint()
	case s.task != nil:
		hint = L.AIRestartHint()
	}
	canSend = mode != boxWorking && !busy && s.ready
	a.mu.Lock()
	pref = a.prefs.SendKey
	a.mu.Unlock()
	return rec, s, mode, busy, canSend, extText, hint, pref
}

// box is the prompt box: what the device is busy with or why a task
// cannot start, then the text (Enter and Shift+Enter as Prefs.SendKey
// says, which its hint repeats) with Send — or Pause or Resume and Stop
// while the task works —, and the chips under it.
func (t *aiTab) box() {
	t.ensureSigs()
	c := ui.Current()
	a := t.app
	a.ensureSigs()

	readAll := func() (AIRecord, aiPaneState, boxMode, bool, bool, string, string, string) {
		t.rev.Get()
		a.uiRev.Get()
		a.statusRev.Get()
		a.prefsRev.Get()
		return t.boxSnapshot()
	}

	// Keep t.textSig aligned with external draft/mode changes without clobbering
	// text while the user is actively typing.
	type syncVal struct {
		mode boxMode
		text string
	}
	_, _, initMode, _, _, _, _, _ := t.boxSnapshot()
	lastMode := boxMode(-1)
	ui.Watch(func() syncVal {
		_, _, mode, _, _, extText, _, _ := readAll()
		return syncVal{mode: mode, text: extText}
	}, func(cur, _ syncVal) {
		if cur.mode != lastMode || cur.mode == boxWorking || (!t.boxFocused && cur.text != t.textSig.Peek()) {
			lastMode = cur.mode
			t.textSig.Set(cur.text)
		}
	})

	ui.Dynamic(func() {
		_, s, mode, busy, _, _, _, _ := readAll()
		if busy {
			ui.Row().Key("ai-busy-"+t.id).Style(style.Width(style.Fill), style.Gap(8), style.Align(style.Center)).Children(func() {
				text := L.AIBusyHere()
				if t.device != "" {
					text = L.AIBusyThere(t.where())
				}
				ui.Text(text).Style(style.FontSize(sizeSmall), toneTextColor(style.Palette.Warning), style.Grow(1))
				ui.Button(L.AIShowTask()).Key("ai-busy-show-" + t.id).OnClick(func() {
					a.openAITask(t.device, s.other.ID, s.other.Instruction)
				})
			})
		}
		if !s.ready && s.why != "" && mode != boxWorking {
			ui.Row().Key("ai-why-"+t.id).Style(style.Width(style.Fill), style.Gap(8), style.Align(style.Center)).Children(func() {
				ui.Text(s.why).Style(style.FontSize(sizeSmall), style.TextColor(style.Palette.TextMuted), style.Grow(1))
				switch {
				case t.device == "" && s.settings != nil:
					ui.Button(L.NavSettings()).Key("ai-setup-" + t.id).OnClick(func() {
						a.openSettings(pageAI)
					})
				case s.link != nil && (s.link.phase.State == "failed" || s.link.phase.State == "closed" || s.link.phase.State == "connected"):
					ui.Button(L.ViewerReconnect()).Key("ai-redial-" + t.id).OnClick(func() {
						if l := a.aiLinkOf(t.device); l != nil {
							l.dial()
						}
					})
				}
			})
		}
	})

	hintFn := func() string {
		_, _, _, _, _, _, hint, _ := readAll()
		return hint
	}
	workingFn := func() bool {
		_, _, mode, _, _, _, _, _ := readAll()
		return mode == boxWorking
	}
	frame := ui.Column().Key("ai-box-"+t.id).Style(style.Width(style.Fill), style.Gap(6), style.Padding(12, 12, 10, 16), style.Radius(aiBoxRadius), style.Background(func() style.Color { return aiRaised(c.Theme()) }), style.BorderWidth(1), style.BorderColor(style.Palette.Border), style.Shadow(style.BoxShadow{X: 0, Y: 2, Blur: 12, Spread: 0, Color: paneShadow}))
	frame.Children(func() {
		in := ui.TextAreaBase(t.textSig).Placeholder(hintFn).
			OnTextKey(func(k ui.TextKey) bool {
				_, s, mode, _, canSend, _, _, pref := t.boxSnapshot()
				if k.Key != ui.KeyEnter || !sendsOnEnter(pref, k.Mods) {
					return false
				}
				if canSend && t.submit(mode, s, k.Text()) {
					k.SetText("")
				}
				return true
			}).OnChange(func() {
			_, _, mode, _, _, _, _, _ := t.boxSnapshot()
			t.typed(mode, t.textSig.Peek())
		}).
			Key("ai-box-in-"+t.id).Style(style.Width(style.Fill), style.MinHeight(aiBoxMinH), style.MaxHeight(aiBoxMaxH)).Label(hintFn).Disabled(workingFn).OnFocus(func(in bool) {
			t.boxFocused = in
		})
		if initMode != boxWorking {
			in.AutoFocus()
		}
		ui.Row().Style(style.Width(style.Fill), style.Gap(4), style.Align(style.Center)).Children(func() {
			ui.Show(func() bool {
				_, _, mode, _, _, _, _, pref := readAll()
				return aiSendHint(pref, mode) != ""
			}, func() {
				ui.Text(func() string {
					_, _, mode, _, _, _, _, pref := readAll()
					return aiSendHint(pref, mode)
				}).Style(style.FontSize(sizeSmall), style.TextColor(style.Palette.TextMuted), style.SingleLine(true), style.MinWidth(0))
			})
			ui.Box().Style(style.Grow(1))
			ui.Dynamic(func() {
				_, s, mode, _, canSend, _, _, _ := readAll()
				if mode == boxWorking && s.task != nil {
					taskID := s.task.ID
					icon, label, command := aiPause, L.AIActionPause(), "pause"
					if s.task.State == "paused" {
						icon, label, command = aiResume, L.AIActionResume(), "resume"
					}
					iconButton("ai-"+command+"-"+t.id, icon, label, func() {
						t.command(taskID, command)
					})
					aiRoundButton("ai-stop-"+t.id, aiStop, L.AIActionStop(), style.Palette.Danger, func() bool { return true }, func() {
						t.command(taskID, "cancel")
					})
					return
				}
				aiRoundButton("ai-send-"+t.id, aiSend, L.AIActionSend(), style.Palette.Accent, func() bool {
					return canSend && strings.TrimSpace(t.textSig.Get()) != ""
				}, func() {
					_, curS, curMode, _, curCan, _, _, _ := t.boxSnapshot()
					if curCan {
						t.submit(curMode, curS, t.textSig.Peek())
					}
				})
			})
		})
	})
	ui.Dynamic(func() {
		rec, s, _, _, _, _, _, _ := readAll()
		t.chips(rec, s)
	})
}

// aiSendHint is what the box says sends it, as the send-key preference
// has it; nothing while the task works or when only Send sends.
func aiSendHint(pref string, mode boxMode) string {
	if mode == boxWorking {
		return ""
	}
	start := mode == boxStart
	switch {
	case pref == "button":
		return ""
	case pref == "shift-enter" && start:
		return L.AIHintStartShift()
	case pref == "shift-enter":
		return L.AIHintSendShift()
	case start:
		return L.AIHintStart()
	}
	return L.AIHintSend()
}

// chips are the line under the box: when to ask, where the task runs (a
// new session's to choose), and its model — on this computer menus that
// change its AI settings; on a host, what is set there.
func (t *aiTab) chips(rec AIRecord, s aiPaneState) {
	a := t.app
	var where func(m *ui.Menu)
	if rec.Task == 0 && t.starting == "" {
		where = t.whereMenu
	}
	ui.Row().Key("ai-chips-"+t.id).Style(style.Width(style.Fill), style.Gap(2), style.Align(style.Center)).Children(func() {
		if t.device != "" {
			dot := style.Palette.TextMuted
			if s.link != nil && s.link.phase.State == "connected" {
				dot = style.Palette.Success
			}
			aiChip("ai-chip-ask-"+t.id, aiShield, style.Transparent, L.AIApprovalOnHost(t.where()), nil)
			aiChip("ai-chip-where-"+t.id, nil, dot, L.AIRunsOn(t.where()), where)
			ui.Box().Style(style.Grow(1))
			if a.hostHas(t.device, featureAISessions) {
				t.thinkingChip(s)
			}
			text := L.AIKeyOf(t.where())
			if s.task != nil && s.task.Model != "" {
				text = L.AIModelKeyOf(t.where(), friendlyModelName(s.task.Model, "", ""))
			}
			aiChip("ai-chip-model-"+t.id, nil, style.Transparent, text, nil)
			return
		}
		set := s.settings
		if set != nil {
			aiChip("ai-chip-ask-"+t.id, aiShield, style.Transparent, L.AIApproval(), func(m *ui.Menu) {
				for _, p := range []struct{ id, label string }{{"auto", L.AIApprovalAutoOption()}, {"every-action", L.AIApprovalEveryOption()}} {
					on := set.Approval == p.id || set.Approval != "every-action" && p.id == "auto"
					m.Item(p.label).Checked(on).OnClick(func() {
						if !on {
							a.saveAISettings(&localapi.AISettings{Approval: p.id}, "")
						}
					})
				}
			})
		}
		if set != nil {
			label := L.AIScopeAll()
			switch len(set.Scope) {
			case 0:
			case 1:
				label = appLabel(set.Scope[0])
			default:
				label = L.AIScopeCount(len(set.Scope))
			}
			aiChip("ai-chip-scope-"+t.id, nil, style.Transparent, label, func(m *ui.Menu) {
				a.refreshAIApps()
				m.Item(L.AIScopeAll()).Checked(len(set.Scope) == 0).OnClick(func() {
					if len(set.Scope) > 0 {
						a.setAIScope(nil)
					}
				})
				a.mu.Lock()
				apps := a.ai.apps
				a.mu.Unlock()
				// Beside the host user needs apps granted (the AI's window).
				m.Item(L.AIBeside()).Checked(set.Beside).Disabled(len(set.Scope) == 0).OnClick(func() {
					a.setAIBeside(!set.Beside)
				})
				m.Separator()
				for _, app := range scopeChoices(apps, set.Scope) {
					on := slices.Contains(set.Scope, app)
					m.Item(appLabel(app)).Checked(on).OnClick(func() {
						scope := slices.DeleteFunc(slices.Clone(set.Scope), func(s string) bool { return s == app })
						if !on {
							scope = append(scope, app)
						}
						if len(scope) == 0 {
							scope = nil
						}
						a.setAIScope(scope)
					})
				}
			})
		}
		if set != nil {
			label := L.AIFoldersAll()
			switch len(set.Folders) {
			case 0:
			case 1:
				label = filepath.Base(set.Folders[0])
			default:
				label = L.AIFoldersCount(len(set.Folders))
			}
			aiChip("ai-chip-folders-"+t.id, nil, style.Transparent, label, func(m *ui.Menu) {
				m.Item(L.AIFoldersAll()).Checked(len(set.Folders) == 0).OnClick(func() {
					if len(set.Folders) > 0 {
						a.setAIFolders(nil)
					}
				})
				for _, f := range set.Folders {
					m.Item(f).Checked(true).OnClick(func() {
						rest := slices.DeleteFunc(slices.Clone(set.Folders), func(s string) bool { return s == f })
						if len(rest) == 0 {
							rest = nil
						}
						a.setAIFolders(rest)
					})
				}
				m.Separator()
				m.Item(L.AIFoldersAdd()).OnClick(func() {
					a.addAIFolder(set.Folders)
				})
				m.Item(L.AIFoldersChecked()).Disabled(true)
			})
		}
		aiChip("ai-chip-where-"+t.id, kindDesktop, style.Transparent, t.where(), where)
		ui.Box().Style(style.Grow(1))
		if set == nil {
			return
		}
		// A finished task goes on with its own source: its model and
		// thinking for the next reply are chosen here, not the settings'.
		var done *localapi.AISource
		if s.task != nil && s.task.State == "done" {
			if i := slices.IndexFunc(set.Sources, func(x localapi.AISource) bool { return x.ID == s.task.Source }); i >= 0 {
				done = &set.Sources[i]
			}
		}
		protocol := ""
		if done != nil {
			protocol = done.Protocol
		} else if set.Model != nil {
			if i := slices.IndexFunc(set.Sources, func(x localapi.AISource) bool { return x.ID == set.Model.Source }); i >= 0 {
				protocol = set.Sources[i].Protocol
			}
		}
		if protocol != "" && protocol != "openai-chat" {
			t.thinkingChip(s)
		}
		if done != nil {
			cur := s.task.Model
			if t.model != nil {
				cur = t.model.ID
			}
			src := done
			aiChip("ai-chip-model-"+t.id, nil, style.Transparent, friendlyModelName(cur, "", ""), func(m *ui.Menu) {
				for _, x := range src.Models {
					m.Item(friendlyModelName(x.ID, x.Name, "")).Radio(x.ID == cur).OnClick(func() {
						if x.ID != cur {
							t.model = &localapi.AIModelRef{Source: src.ID, ID: x.ID}
							t.bump()
						}
					})
				}
			})
			return
		}
		labels, refs, cur := aiModelChoices(set)
		if len(labels) == 0 {
			return
		}
		if cur == "" {
			cur = L.AIModel()
		}
		aiChip("ai-chip-model-"+t.id, nil, style.Transparent, cur, func(m *ui.Menu) {
			for i, label := range labels {
				m.Item(label).Checked(label == cur).OnClick(func() {
					if label != cur {
						ref := refs[i]
						a.saveAISettings(&localapi.AISettings{Model: &ref}, "")
					}
				})
			}
		})
	})
}

// whereMenu chooses the device a new session runs on: this computer, or
// one this computer connected to (moveTo).
func (t *aiTab) whereMenu(m *ui.Menu) {
	a := t.app
	m.Item(L.PickThisComputer()).Checked(t.device == "" && t.on == "").OnClick(func() {
		t.moveTo("")
		t.on = ""
		t.bump()
		a.bumpUI()
	})
	a.mu.Lock()
	var rows []deviceRow
	if a.status != nil {
		rows = deviceRows(a.status, a.prefs)
	}
	var panes []localapi.AIPane
	if a.ai.settings != nil {
		panes = a.ai.settings.Panes
	}
	a.mu.Unlock()
	// Panes this computer's GUI lets its AI work in ("AI on a pane").
	for _, p := range panes {
		m.Item(p.Name).Checked(t.device == "" && t.on == p.ID).OnClick(func() {
			t.moveTo("")
			t.on = p.ID
			t.bump()
			a.bumpUI()
		})
	}
	if len(rows) > 0 {
		m.Separator()
	}
	for _, r := range rows {
		m.Item(r.name()).Checked(t.device == r.id).OnClick(func() {
			t.moveTo(r.id)
		})
	}
}

// aiChip is a chip under an AI session's box: an icon or a dot, its words
// and, when build fills a menu, a chevron (a menu button); words only
// without one.
func aiChip(key string, icon *ui.SVG, dot style.Color, text string, build func(m *ui.Menu)) {
	var chip ui.Element
	baseAttrs := []style.Attr{style.Height(aiChipH), style.Padding(0, 10), style.Radius(8), style.MinWidth(0)}
	if build != nil {
		chip = ui.ButtonBase().Key(key).Label(text).Style(append(baseAttrs, style.Hover(style.Background(style.Palette.SurfaceHover)))...).Menu(build)
	} else {
		chip = ui.Row().Key(key).Style(baseAttrs...)
	}
	chip.Tooltip(text).Children(func() {
		ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
			switch {
			case icon != nil:
				ui.Icon(icon).Style(style.FontSize(statusIconSize), style.TextColor(style.Palette.TextMuted))
			case dot.A > 0:
				ui.Box().Style(style.Width(onlineDot), style.Height(onlineDot), style.Radius(onlineDot/2), style.Background(dot))
			}
			ui.Text(text).Style(style.FontSize(sizeSmall), style.FontWeight(500), style.TextColor(style.Palette.TextMuted), style.SingleLine(true))
			if build != nil {
				ui.Icon(aiChevron).Style(style.FontSize(aiChevronSize), style.TextColor(style.Palette.TextMuted))
			}
		})
	})
}

// aiRoundButton is the box's round send or stop button, in col; dimmed
// and inert while off.
func aiRoundButton(key string, icon *ui.SVG, label string, col style.Color, on func() bool, onClick func()) {
	b := ui.ButtonBase().Key(key).Style(
		style.Width(aiSendSize), style.Height(aiSendSize), style.Radius(aiSendSize/2),
		style.Align(style.Center), style.Justify(style.Center), style.NoShrink(true),
		style.Background(func() style.Color {
			if on() {
				return col
			}
			return style.Palette.TextMuted.Alpha(0.35)
		}),
	).Label(label).Tooltip(label).Disabled(func() bool { return !on() }).OnClick(onClick)
	b.Children(func() { ui.Icon(icon).Style(style.FontSize(navIconSize), style.TextColor(closeHoverText)) })
}

// aiRaised is the face of what stands on an AI pane — the prompt box, the
// suggestions —: the pane's own in light, a little lighter in dark.
func aiRaised(th *ui.Theme) style.Color {
	if th.Dark {
		return style.RGBA(255, 255, 255, 0.04)
	}
	return th.Background
}

// titleExtras follow the session's title in its pane's header: Rename,
// and its task's state when it waits for the user or is paused.
func (t *aiTab) titleExtras() {
	t.ensureSigs()
	t.app.ensureSigs()
	iconButton("head-rename-"+t.id, aiRename, L.AIRename(), func() {
		if t.renaming == nil {
			name := ""
			if r, ok := t.app.aiRecord(t.id); ok {
				name = r.Title
			}
			t.renaming = &name
			t.app.bumpUI()
		} else {
			t.rename(*t.renaming)
		}
	})
	ui.Dynamic(func() {
		t.rev.Get()
		t.app.uiRev.Get()
		t.app.statusRev.Get()
		t.app.prefsRev.Get()
		rec, ok := t.app.aiRecord(t.id)
		if !ok {
			return
		}
		if task := t.state(rec).task; task != nil {
			if task.State == "done" && (t.device == "" || t.app.hostHas(t.device, featureAISessions)) {
				t.moreMenu(task)
			}
			switch {
			case task.State == "approval":
				statePill(L.AIWaitingForYou(), style.Palette.Warning)
			case task.State == "paused":
				statePill(L.AIStatePaused(), style.Palette.Warning)
			case task.Compacting:
				statePill(L.AICompacting(), style.Palette.Accent)
			}
		}
	})
}

// moreMenu is the header's menu for a finished task, this computer's or a
// host's that announced "ai-sessions": Duplicate, Continue from an earlier
// reply (a fork after that reply's run), Compact conversation and Export
// as Markdown.
func (t *aiTab) moreMenu(task *localapi.AITask) {
	a := t.app
	id, instruction, runs, can, compacting := task.ID, task.Instruction, slices.Clone(task.Runs), task.Resumable, task.Compacting
	fork := func(run *int) {
		if t.device == "" {
			a.aiFork(t, id, run)
			return
		}
		a.hostFork(t, id, instruction, run)
	}
	iconButtonBase("head-more-"+t.id, rowMore, L.ActionMore()).Menu(func(m *ui.Menu) {
		m.Item(L.AIDuplicate()).Disabled(!can).OnClick(func() {
			fork(nil)
		})
		if len(runs) > 1 {
			m.Submenu(L.AIContinueFrom(), func(m *ui.Menu) {
				for i, r := range runs[:len(runs)-1] {
					m.Item(L.AIContinueAfter(clipText(r.Message, 40))).Disabled(!can).OnClick(func() {
						fork(&i)
					})
				}
			})
		}
		m.Item(L.AICompact()).Disabled(!can || compacting).OnClick(func() {
			if t.device == "" {
				a.aiCompact(id)
			} else if l := a.aiLinkOf(t.device); l != nil {
				l.send(map[string]any{"type": "ai-command", "id": id, "command": "compact"})
			}
		})
		m.Separator()
		m.Item(L.AIExport()).OnClick(func() {
			if t.device == "" {
				go a.aiExport(id, t.title())
			} else if l := a.aiLinkOf(t.device); l != nil {
				go a.hostExport(l, id, t.title())
			}
		})
	})
}

// clipText is s on one line, cut to n characters with an ellipsis.
func clipText(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > n {
		return string(r[:n-1]) + "…"
	}
	return s
}

// thinkingLabel is a thinking level in words ("" is the usual, High).
func thinkingLabel(level string) string {
	switch level {
	case "low":
		return L.AIThinkingLow()
	case "medium":
		return L.AIThinkingMedium()
	case "max":
		return L.AIThinkingMax()
	}
	return L.AIThinkingHigh()
}

// headButtons are the header's own buttons on a host's session: Watch its
// screen, which opens its desktop beside the session (its icon alone in a
// narrow pane).
func (t *aiTab) headButtons(narrow bool) {
	if t.device == "" {
		return
	}
	if narrow {
		iconButton("head-watch-"+t.id, kindDesktop, L.AIWatchScreen(), func() {
			t.app.watchScreen(t)
		})
		return
	}
	b := ui.Button("").Key("head-watch-"+t.id).Label(L.AIWatchScreen()).Style(style.Height(aiChipH), style.Padding(0, 10), style.Margin(0, 6, 0, 0))
	b.Children(func() {
		ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
			ui.Icon(kindDesktop).Style(style.FontSize(statusIconSize))
			ui.Text(L.AIWatchScreen()).Style(style.FontSize(sizeSmall), style.FontWeight(500), style.SingleLine(true))
		})
	})
	b.OnClick(func() {
		t.app.watchScreen(t)
	})
}

// renameField is the session's title being typed in its header: Enter
// keeps it, Escape leaves it as it was.
func (t *aiTab) renameField() {
	nameSig := ui.NewSignal(*t.renaming)
	ui.TextInput(nameSig).
		OnSubmit(func() {
			t.rename(nameSig.Peek())
		}).OnChange(func() {
		if t.renaming != nil {
			*t.renaming = nameSig.Peek()
		}
	}).
		Key("head-rename-in-"+t.id).Style(style.Width(aiRenameW)).AutoFocus().Label(L.AIRename()).OnShortcut(0, ui.KeyEscape, func() {
		t.renaming = nil
		t.app.bumpUI()
	})
}

// aiStateWord is a task's state in a word, as recent tasks show it.
func aiStateWord(state string) string {
	switch state {
	case "running":
		return L.AIStateRunning()
	case "approval":
		return L.AIWaitingForYou()
	case "paused":
		return L.AIStatePaused()
	case "done":
		return L.AIStateDone()
	case "failed":
		return L.AIStateFailed()
	case "cancelled":
		return L.AIStateCancelled()
	}
	return L.AIStarting()
}

// aiWhen is when a task last changed, as recent tasks say it: the time
// today, yesterday, else the date.
func aiWhen(at int64, now time.Time) string {
	t := time.Unix(at, 0).In(now.Location())
	y, m, d := now.Date()
	today := time.Date(y, m, d, 0, 0, 0, 0, now.Location())
	switch {
	case !t.Before(today):
		return t.Format("15:04")
	case !t.Before(today.AddDate(0, 0, -1)):
		return L.AIYesterday()
	}
	return t.Format("01-02")
}

// thinkingChip chooses how much the model thinks from the next start or
// reply: Low, Medium, High or Max; it shows the chosen level, else a
// running or finished task's own, else the usual (High).
func (t *aiTab) thinkingChip(s aiPaneState) {
	level := t.thinking
	if level == "" && s.task != nil && (s.task.State == "done" || !aiFinished(s.task.State)) {
		level = s.task.Thinking
	}
	aiChip("ai-chip-thinking-"+t.id, nil, style.Transparent, L.AIThinking(thinkingLabel(level)), func(m *ui.Menu) {
		for _, k := range []string{"low", "medium", "high", "max"} {
			on := k == level || level == "" && k == "high"
			m.Item(thinkingLabel(k)).Radio(on).OnClick(func() {
				if !on {
					t.thinking = k
					t.bump()
				}
			})
		}
	})
}
