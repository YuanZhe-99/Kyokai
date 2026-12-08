package gui

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"github.com/YuanZhe-99/Kyokai/internal/localapi"
	L "github.com/YuanZhe-99/Kyokai/locales"
)

// aiTemplate is a provider people can add with its address filled in
// (doc/en-us/computer-use.md, "Providers"). The OpenAI-compatible ones come
// from MyApps-AI's catalog, keeping those whose API takes images and tool
// calls.
type aiTemplate struct {
	id, name string
	// protocol is "anthropic", "openai-responses" or "openai-chat".
	protocol  string
	endpoints []aiEndpoint
	// model is suggested for a new source; empty: the user adds or lists.
	model string
}

// aiEndpoint is one of a template's sites.
type aiEndpoint struct{ label, url string }

func one(url string) []aiEndpoint { return []aiEndpoint{{"", url}} }

// aiTemplates are offered by name; Custom comes last.
var aiTemplates = []aiTemplate{
	{"anthropic", "Claude (Anthropic)", "anthropic", one("https://api.anthropic.com/v1"), "claude-opus-5-5"},
	{"openai", "OpenAI", "openai-responses", one("https://api.openai.com/v1"), "gpt-6.1-sol"},
	{"openrouter", "OpenRouter", "openai-chat", one("https://openrouter.ai/api/v1"), ""},
	{"dashscope", "Alibaba Cloud Model Studio", "openai-chat", []aiEndpoint{
		{"International (Singapore)", "https://dashscope-intl.aliyuncs.com/compatible-mode/v1"},
		{"China (Beijing)", "https://dashscope.aliyuncs.com/compatible-mode/v1"}}, ""},
	{"qianfan", "Baidu Qianfan", "openai-chat", one("https://qianfan.baidubce.com/v2"), ""},
	{"deepinfra", "Deep Infra", "openai-chat", one("https://api.deepinfra.com/v1/openai"), ""},
	{"fireworks", "Fireworks AI", "openai-chat", one("https://api.fireworks.ai/inference/v1"), ""},
	{"githubModels", "GitHub Models", "openai-chat", one("https://models.github.ai/inference"), ""},
	{"gemini", "Google Gemini", "openai-chat", one("https://generativelanguage.googleapis.com/v1beta/openai"), ""},
	{"groq", "Groq", "openai-chat", one("https://api.groq.com/openai/v1"), ""},
	{"huggingface", "Hugging Face Inference Providers", "openai-chat", one("https://router.huggingface.co/v1"), ""},
	{"llamacppServer", "llama.cpp server", "openai-chat", one("http://localhost:8080/v1"), ""},
	{"lmstudio", "LM Studio", "openai-chat", one("http://localhost:1234/v1"), ""},
	{"minimax", "MiniMax", "openai-chat", []aiEndpoint{
		{"api.minimax.io", "https://api.minimax.io/v1"}, {"api.minimaxi.com", "https://api.minimaxi.com/v1"}}, ""},
	{"mistral", "Mistral AI", "openai-chat", one("https://api.mistral.ai/v1"), ""},
	{"moonshot", "Moonshot AI (Kimi)", "openai-chat", []aiEndpoint{
		{"api.moonshot.ai", "https://api.moonshot.ai/v1"}, {"api.moonshot.cn", "https://api.moonshot.cn/v1"}}, ""},
	{"nvidia", "NVIDIA NIM", "openai-chat", one("https://integrate.api.nvidia.com/v1"), ""},
	{"ollama", "Ollama", "openai-chat", one("http://localhost:11434/v1"), ""},
	{"siliconflow", "SiliconFlow", "openai-chat", []aiEndpoint{
		{"api.siliconflow.com", "https://api.siliconflow.com/v1"}, {"api.siliconflow.cn", "https://api.siliconflow.cn/v1"}}, ""},
	{"stepfun", "StepFun", "openai-chat", one("https://api.stepfun.com/v1"), ""},
	{"hunyuan", "Tencent Hunyuan", "openai-chat", one("https://api.hunyuan.cloud.tencent.com/v1"), ""},
	{"together", "Together AI", "openai-chat", one("https://api.together.xyz/v1"), ""},
	{"volcengine", "Volcengine Ark", "openai-chat", one("https://ark.cn-beijing.volces.com/api/v3"), ""},
	{"xai", "xAI", "openai-chat", one("https://api.x.ai/v1"), ""},
	{"zhipu", "Z.ai / BigModel", "openai-chat", []aiEndpoint{
		{"Z.ai", "https://api.z.ai/api/paas/v4"}, {"BigModel", "https://open.bigmodel.cn/api/paas/v4"}}, ""},
	{"custom", "", "openai-chat", one(""), ""},
}

// aiProtocols are the formats a custom source may use, in the order the
// editor offers them.
var aiProtocols = []string{"openai-chat", "anthropic", "openai-responses"}

func templateOf(id string) aiTemplate {
	for _, t := range aiTemplates {
		if t.id == id {
			return t
		}
	}
	return aiTemplates[len(aiTemplates)-1]
}

func templateName(t aiTemplate) string {
	if t.id == "custom" {
		return L.AICustom()
	}
	return t.name
}

// aiEdit is the source being added or changed; its key field is
// write-only.
type aiEdit struct {
	isNew    bool
	src      localapi.AISource
	key      string
	newModel string
	// fetched are the models the source listed, labels their names as
	// shown (made once, modelLabels); pick is the chosen one.
	fetched []localapi.AIModel
	labels  []string
	pick    string
}

// isLocal reports whether a URL names this computer (no key needed).
func isLocal(url string) bool {
	for _, p := range []string{"http://localhost", "http://127.", "http://[::1]"} {
		if strings.HasPrefix(url, p) {
			return true
		}
	}
	return false
}

// aiReady reports whether the chosen model's source can be used: it has a
// key, or is a server on this computer.
func aiReady(s *localapi.AISettings) bool {
	if s == nil || s.Model == nil {
		return false
	}
	src := aiSource(s, s.Model.Source)
	return src != nil && (s.Keys[src.ID] || src.Protocol == "openai-chat" && isLocal(src.URL))
}

func aiSource(s *localapi.AISettings, id string) *localapi.AISource {
	for i := range s.Sources {
		if s.Sources[i].ID == id {
			return &s.Sources[i]
		}
	}
	return nil
}

// aiModelLabel names a model for people: OpenRouter's "Vendor: Model",
// with the source when it is not the vendor's own.
func aiModelLabel(src *localapi.AISource, m localapi.AIModel) string {
	name := friendlyModelName(m.ID, m.Name, src.Name)
	if t := templateOf(src.Template); t.protocol == "openai-chat" || t.id == "custom" {
		return name + " · " + src.Name
	}
	return name
}

// aiTaskModel names a task's model by its source on this computer.
func aiTaskModel(s *localapi.AISettings, task *localapi.AITask) string {
	if s != nil {
		if src := aiSource(s, task.Source); src != nil {
			return aiModelLabel(src, localapi.AIModel{ID: task.Model})
		}
	}
	return friendlyModelName(task.Model, "", "")
}

// aiModelChoices are the models tasks may use — every model of every
// source, by its name (aiModelLabel) — and the one chosen's name.
func aiModelChoices(s *localapi.AISettings) (labels []string, refs []localapi.AIModelRef, cur string) {
	for i := range s.Sources {
		src := &s.Sources[i]
		for _, m := range src.Models {
			label := aiModelLabel(src, m)
			labels = append(labels, label)
			refs = append(refs, localapi.AIModelRef{Source: src.ID, ID: m.ID})
			if s.Model != nil && *s.Model == refs[len(refs)-1] {
				cur = label
			}
		}
	}
	return labels, refs, cur
}

// aiProviders are the AI page's settings: Defaults for new tasks (the model
// and when to ask), the providers with their models and key — Add provider
// from a template beside the title, the editor under its row — and who
// else may run tasks here (set in Access).
func (a *App) aiProviders() {
	a.ensureSigs()
	ui.Dynamic(func() {
		a.uiRev.Get()
		a.statusRev.Get()
		a.mu.Lock()
		s, edit, busy, pick := a.ai.settings, a.ai.edit, a.busy["ai"], a.ai.template
		protected := a.protected()
		a.mu.Unlock()
		if s == nil {
			ui.Row().Key("ai-loading").Style(style.Padding(18, 0, 0, 0)).Children(func() { busyMark(L.AISettingsTitle(), busySizeLarge) })
			return
		}
		labels, refs, cur := aiModelChoices(s)
		modelSig := ui.NewSignal(cur)
		policies := []string{L.AIApprovalAutoOption(), L.AIApprovalEveryOption()}
		policy := policies[0]
		if s.Approval == "every-action" {
			policy = policies[1]
		}
		policySig := ui.NewSignal(policy)
		a.section("ai-defaults", L.SectionAIDefaults(), nil, func(r *rows) {
			r.row("ai-model", tile(navAI), setting{title: L.AIModel(), about: L.AIModelAbout()}, func() {
				ui.Select(modelSig, labels).Key("ai-model-sel").Style(style.Width(280)).Disabled(busy).OnChange(func() {
					if i := slices.Index(labels, modelSig.Peek()); i >= 0 {
						ref := refs[i]
						a.saveAISettings(&localapi.AISettings{Model: &ref}, "")
					}
				})
			})
			r.row("ai-policy", tile(rowCheck), setting{title: L.AIApproval(), about: L.AIApprovalAbout()}, func() {
				ui.Select(policySig, policies).Key("ai-policy-sel").Style(style.Width(280)).Disabled(busy).OnChange(func() {
					if i := slices.Index(policies, policySig.Peek()); i >= 0 {
						a.saveAISettings(&localapi.AISettings{Approval: []string{"auto", "every-action"}[i]}, "")
					}
				})
			})
		})
		names := make([]string, len(aiTemplates))
		for i, tp := range aiTemplates {
			names[i] = templateName(tp)
		}
		if pick == "" {
			pick = names[2] // OpenRouter
		}
		pickSig := ui.NewSignal(pick)
		aside := func() {
			ui.Select(pickSig, names).Key("ai-template").Style(style.Width(200)).Disabled(edit != nil).OnChange(func() {
				a.mu.Lock()
				a.ai.template = pickSig.Peek()
				a.mu.Unlock()
			})
			ui.Button(L.AIAddSource()).Key("ai-add").Disabled(busy || edit != nil).OnClick(func() {
				tp := aiTemplates[max(0, slices.Index(names, pickSig.Peek()))]
				a.update(func() { a.ai.edit = newAIEdit(s, tp) })
			})
		}
		a.section("ai-sources", L.AISources(), aside, func(r *rows) {
			if edit != nil && edit.isNew {
				r.block("ai-editor-new", func() { a.aiSourceEditor(edit, busy) })
			}
			for i := range s.Sources {
				src := s.Sources[i]
				state, col := L.AINoKeyShort(), style.Palette.Warning
				switch {
				case s.Keys[src.ID]:
					state, col = L.AIKeyShort(), style.Palette.Success
				case src.Protocol == "openai-chat" && isLocal(src.URL):
					state, col = L.AINoKeyNeeded(), style.Palette.TextMuted
				}
				about := fmt.Sprintf("%s · %s", templateName(templateOf(src.Template)), L.AIModelCount(len(src.Models)))
				r.row("ai-src-"+src.ID, letterTile(src.Name), setting{title: src.Name, about: about}, func() {
					ui.Text(state).Style(style.FontSize(sizeSmall), toneTextColor(col))
					ui.Button(L.AIEditSource()).Key("ai-src-edit-" + src.ID).Disabled(busy || edit != nil).OnClick(func() {
						a.update(func() { a.ai.edit = &aiEdit{src: src} })
					})
					ui.Button(L.ActionRemove()).Key("ai-src-rm-" + src.ID).Disabled(busy || edit != nil || len(s.Sources) == 1).OnClick(func() {
						a.removeAISource(src.ID)
					})
				})
				if edit != nil && !edit.isNew && edit.src.ID == src.ID {
					r.block("ai-editor-"+src.ID, func() { a.aiSourceEditor(edit, busy) })
				}
			}
		})
		if protected {
			return // Access stays hidden until protected mode is off
		}
		a.section("ai-others", L.SectionOtherDevices(), nil, func(r *rows) {
			r.row("ai-who", tile(navPermissions), setting{title: L.AIWhoMay(), about: L.AIWhoMayAbout()}, func() {
				ui.Button(L.NavAccess()).Key("ai-open-access").OnClick(func() {
					a.mu.Lock()
					a.page = pageAccess
					a.mu.Unlock()
					a.bumpUI()
				})
			})
		})
	})
}

// newAIEdit starts a new source from a template, with an id no other
// source has.
func newAIEdit(s *localapi.AISettings, tp aiTemplate) *aiEdit {
	id := strings.ToLower(tp.id)
	for n := 2; aiSource(s, id) != nil; n++ {
		id = fmt.Sprintf("%s-%d", strings.ToLower(tp.id), n)
	}
	src := localapi.AISource{ID: id, Name: templateName(tp), Template: tp.id, Protocol: tp.protocol, URL: tp.endpoints[0].url}
	if tp.model != "" {
		src.Models = []localapi.AIModel{{ID: tp.model}}
	}
	return &aiEdit{isNew: true, src: src}
}

// aiSourceEditor edits one source: its name, address, format (custom
// only), key and models.
func (a *App) aiSourceEditor(e *aiEdit, busy bool) {
	nameSig := ui.NewSignal(e.src.Name)
	urlSig := ui.NewSignal(e.src.URL)
	protoIdx := ui.NewSignal(max(0, slices.Index(aiProtocols, e.src.Protocol)))
	keySig := ui.NewSignal(e.key)
	newModelSig := ui.NewSignal(e.newModel)
	tp := templateOf(e.src.Template)
	syncEdit := func() {
		a.mu.Lock()
		if a.ai.edit != nil {
			a.ai.edit.src.Name = nameSig.Peek()
			a.ai.edit.src.URL = urlSig.Peek()
			a.ai.edit.src.Protocol = aiProtocols[protoIdx.Peek()]
			a.ai.edit.key = keySig.Peek()
			a.ai.edit.newModel = newModelSig.Peek()
		}
		a.mu.Unlock()
	}
	ui.Column().Key("ai-editor").Style(style.Gap(gap), style.Width(style.Fill), style.Padding(8, 0)).Children(func() {
		ui.Text(templateName(tp)).Style(style.FontWeight(style.Bold))
		ui.Text(L.AISourceName())
		ui.TextInput(nameSig).OnChange(syncEdit).Key("ai-ed-name").Style(style.Width(style.Fill)).Disabled(busy)
		ui.Text(L.AISourceAddress())
		if len(tp.endpoints) > 1 {
			labels := make([]string, len(tp.endpoints))
			for i, ep := range tp.endpoints {
				labels[i] = ep.label
			}
			cur := labels[0]
			for _, ep := range tp.endpoints {
				if ep.url == e.src.URL {
					cur = ep.label
				}
			}
			epSig := ui.NewSignal(cur)
			ui.Select(epSig, labels).Key("ai-ed-endpoint").Style(style.Width(300)).Disabled(busy).OnChange(func() {
				if i := slices.Index(labels, epSig.Peek()); i >= 0 {
					urlSig.Set(tp.endpoints[i].url)
					syncEdit()
				}
			})
		}
		ui.TextInput(urlSig).Placeholder("https://…/v1").OnChange(syncEdit).Key("ai-ed-url").Style(style.Width(style.Fill)).Disabled(busy)
		if tp.id == "custom" {
			ui.Text(L.AISourceFormat())
			ui.Segmented(protoIdx, L.AIProtocolChat(), L.AIProtocolAnthropic(), L.AIProtocolResponses()).Key("ai-ed-proto").OnChange(func() {
				syncEdit()
				a.bumpUI()
			})
		}
		ui.Show(func() bool { return aiProtocols[protoIdx.Get()] == "openai-chat" }, func() {
			ui.Text(L.AIChatNote()).Style(style.FontSize(sizeSmall), style.TextColor(style.Palette.TextMuted))
		})
		ui.Text(L.AIKey())
		ui.TextInput(keySig).Password(true).OnChange(syncEdit).Key("ai-ed-key").Style(style.Width(style.Fill)).Disabled(busy)
		a.mu.Lock()
		stored := a.ai.settings != nil && a.ai.settings.Keys[e.src.ID]
		a.mu.Unlock()
		ui.Text(func() string {
			switch {
			case stored:
				return L.AIKeyStored()
			case aiProtocols[protoIdx.Get()] == "openai-chat" && isLocal(urlSig.Get()):
				return L.AINoKeyNeeded()
			}
			return L.AIKeyMissing()
		}).Style(style.FontSize(sizeSmall), style.TextColor(style.Palette.TextMuted))
		ui.Text(L.AIModels())
		for i, m := range e.src.Models {
			ui.Row().Key("ai-ed-m-"+m.ID).Style(style.Gap(gap), style.Align(style.Center)).Children(func() {
				ui.Column().Style(style.Grow(1), style.Gap(2)).Children(func() {
					ui.Text(friendlyModelName(m.ID, m.Name, e.src.Name))
					ui.Text(m.ID).Style(style.FontSize(sizeSmall), style.TextColor(style.Palette.TextMuted)).Selectable()
				})
				if e.src.Protocol == "openai-chat" {
					labels := coordinateLabels()
					coordSig := ui.NewSignal(labels[max(0, slices.Index(aiCoordinates, m.Coordinates))])
					ui.Select(coordSig, labels).Key("ai-ed-m-xy-" + m.ID).Style(style.Width(240)).Disabled(busy).OnChange(func() {
						if j := slices.Index(labels, coordSig.Peek()); j >= 0 {
							syncEdit()
							a.update(func() {
								if a.ai.edit != nil && i < len(a.ai.edit.src.Models) {
									a.ai.edit.src.Models = slices.Clone(a.ai.edit.src.Models)
									a.ai.edit.src.Models[i].Coordinates = aiCoordinates[j]
								}
							})
						}
					})
				}
				ui.Button(L.ActionRemove()).Key("ai-ed-m-rm-" + m.ID).Disabled(busy).OnClick(func() {
					syncEdit()
					a.update(func() {
						if a.ai.edit != nil && i < len(a.ai.edit.src.Models) {
							a.ai.edit.src.Models = slices.Delete(slices.Clone(a.ai.edit.src.Models), i, i+1)
						}
					})
				})
			})
		}
		if e.src.Protocol == "openai-chat" && len(e.src.Models) > 0 {
			ui.Text(L.AICoordinates()+": "+L.AICoordinatesNote()).Style(style.FontSize(sizeSmall), style.TextColor(style.Palette.TextMuted))
		}
		ui.Row().Style(style.Gap(gap), style.Align(style.Center)).Children(func() {
			addNewModel := func() {
				id := strings.TrimSpace(newModelSig.Peek())
				if id == "" || busy {
					return
				}
				syncEdit()
				newModelSig.Set("")
				a.update(func() {
					if a.ai.edit != nil {
						a.ai.edit.src.Models = addModel(a.ai.edit.src.Models, localapi.AIModel{ID: id})
						a.ai.edit.newModel = ""
					}
				})
			}
			ui.TextInput(newModelSig).Placeholder(L.AIModelID()).OnChange(syncEdit).OnSubmit(addNewModel).Key("ai-ed-new").Style(style.Grow(1)).Disabled(busy)
			ui.Button(L.AIAddModel()).Key("ai-ed-add").Disabled(func() bool {
				return busy || strings.TrimSpace(newModelSig.Get()) == ""
			}).OnClick(addNewModel)
		})
		// Listing asks the provider; only for a saved source, with its key.
		if !e.isNew {
			ui.Row().Style(style.Gap(gap), style.Align(style.Center)).Children(func() {
				ui.Button(L.AIListModels()).Key("ai-ed-list").Disabled(busy).OnClick(func() {
					syncEdit()
					a.listAIModels(e.src.ID, nameSig.Peek())
				})
				if labels := e.labels; len(labels) > 0 {
					pick := e.pick
					if pick == "" {
						pick = labels[0]
					}
					pickSig := ui.NewSignal(pick)
					ui.Select(pickSig, labels).Key("ai-ed-fetched").Style(style.Width(320)).OnChange(func() {
						a.mu.Lock()
						if a.ai.edit != nil {
							a.ai.edit.pick = pickSig.Peek()
						}
						a.mu.Unlock()
					})
					ui.Button(L.AIAddModel()).Key("ai-ed-fetched-add").Disabled(busy).OnClick(func() {
						syncEdit()
						idx := max(0, slices.Index(labels, pickSig.Peek()))
						a.update(func() {
							if a.ai.edit != nil && idx < len(e.fetched) {
								a.ai.edit.src.Models = addModel(a.ai.edit.src.Models, e.fetched[idx])
							}
						})
					})
				}
			})
		}
		ui.Row().Style(style.Gap(gap)).Children(func() {
			ui.Button(L.ActionSave()).Key("ai-ed-save").Disabled(func() bool {
				return busy || len(e.src.Models) == 0 || strings.TrimSpace(nameSig.Get()) == ""
			}).OnClick(func() {
				syncEdit()
				a.mu.Lock()
				if a.ai.edit == nil {
					a.mu.Unlock()
					return
				}
				cur := *a.ai.edit
				a.mu.Unlock()
				a.saveAISource(cur)
			})
			ui.Button(L.ActionCancel()).Key("ai-ed-cancel").Disabled(busy).OnClick(func() {
				a.update(func() { a.ai.edit = nil })
			})
		})
	})
}

// aiCoordinates are the engine's coordinate modes in the order the source
// editor offers them; "" is automatic (by the model's name).
var aiCoordinates = []string{"", "pixels", "0-999", "0-1000", "smart-resize-28", "smart-resize-32"}

// coordinateLabels names aiCoordinates for people, in the same order.
func coordinateLabels() []string {
	return []string{L.AICoordAuto(), L.AICoordPixels(), L.AICoordGrid999(), L.AICoordGrid1000(), L.AICoordResize28(), L.AICoordResize32()}
}

func addModel(models []localapi.AIModel, m localapi.AIModel) []localapi.AIModel {
	if slices.ContainsFunc(models, func(x localapi.AIModel) bool { return x.ID == m.ID }) {
		return models
	}
	return append(slices.Clone(models), m)
}

// saveAISource stores the edited source (and its key when one was typed);
// a new source's first model becomes the one tasks use.
func (a *App) saveAISource(f aiEdit) {
	a.mu.Lock()
	s := a.ai.settings
	a.mu.Unlock()
	if s == nil {
		return
	}
	src := f.src
	src.Name, src.URL = strings.TrimSpace(src.Name), strings.TrimSpace(src.URL)
	sources := slices.Clone(s.Sources)
	if i := slices.IndexFunc(sources, func(x localapi.AISource) bool { return x.ID == src.ID }); i >= 0 {
		sources[i] = src
	} else {
		sources = append(sources, src)
	}
	change := &localapi.AISettings{Sources: sources}
	// The chosen model must still exist; a new source's first model is
	// chosen.
	if f.isNew || s.Model == nil || s.Model.Source == src.ID && !slices.ContainsFunc(src.Models, func(m localapi.AIModel) bool { return m.ID == s.Model.ID }) {
		change.Model = &localapi.AIModelRef{Source: src.ID, ID: src.Models[0].ID}
	}
	a.saveAISettings(change, f.key, src.ID)
}

// removeAISource drops a source (and its key); the chosen model moves to
// the first remaining source's first model when it was the removed one's.
func (a *App) removeAISource(id string) {
	a.mu.Lock()
	s := a.ai.settings
	a.mu.Unlock()
	sources := slices.DeleteFunc(slices.Clone(s.Sources), func(x localapi.AISource) bool { return x.ID == id })
	if len(sources) == 0 {
		return
	}
	change := &localapi.AISettings{Sources: sources}
	if s.Model == nil || s.Model.Source == id {
		change.Model = &localapi.AIModelRef{Source: sources[0].ID, ID: sources[0].Models[0].ID}
	}
	a.saveAISettings(change, "")
}

// saveAISettings sends a change, then the key typed for a source.
// Side effects: the engine stores the key in its secrets store.
func (a *App) saveAISettings(change *localapi.AISettings, key string, source ...string) {
	a.update(func() { a.busy["ai"] = true })
	go func() {
		resp, err := a.requestWith(localapi.Request{Type: localapi.RequestAISettingsSet, AISettings: change})
		if err == nil && key != "" && len(source) == 1 {
			resp, err = a.requestWith(localapi.Request{Type: localapi.RequestAIKeySet, AIKey: &localapi.AIKey{Source: source[0], Key: &key}})
		}
		a.update(func() {
			delete(a.busy, "ai")
			var refused *localapi.RequestError
			switch {
			case errors.As(err, &refused):
				a.setToast(refused.Message, true)
			case err != nil || resp.AISettings == nil:
				a.setToast(L.EngineDown(), true)
			default:
				a.ai.settings, a.ai.edit = resp.AISettings, nil
				a.setToast(L.AISaved(), false)
			}
		})
	}()
}

// listAIModels asks a source for its models (only on this request), and
// names them once here, not in every frame (modelLabels); name is the
// source's.
func (a *App) listAIModels(source, name string) {
	a.update(func() { a.busy["ai"] = true })
	go func() {
		resp, err := a.requestWith(localapi.Request{Type: localapi.RequestAIModels, Source: source})
		var labels []string
		if err == nil {
			labels = modelLabels(resp.AIModels, name)
		}
		a.update(func() {
			delete(a.busy, "ai")
			var refused *localapi.RequestError
			switch {
			case errors.As(err, &refused):
				a.setToast(refused.Message, true)
			case err != nil:
				a.setToast(L.EngineDown(), true)
			case a.ai.edit != nil:
				a.ai.edit.fetched, a.ai.edit.labels, a.ai.edit.pick = resp.AIModels, labels, ""
				if len(resp.AIModels) == 0 {
					a.setToast(L.AINoModelsListed(), true)
				}
			}
		})
	}()
}

// modelLabels are the names the provider editor shows for the models a
// source listed (friendlyModelName, a dozen patterns each).
func modelLabels(models []localapi.AIModel, source string) []string {
	labels := make([]string, len(models))
	for i, m := range models {
		labels[i] = friendlyModelName(m.ID, m.Name, source)
	}
	return labels
}
