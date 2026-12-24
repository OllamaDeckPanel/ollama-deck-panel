// SPDX-License-Identifier: AGPL-3.0-or-later
package main

// Rules of a Telegram group: which messages the bot answers, which it ignores, and what
// happens with the rest. The owner edits them on the group's rules page.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

type tgRules struct {
	// answered
	Mention  bool     `json:"mention"`  // @bot
	Reply    bool     `json:"reply"`    // replies to the bot's messages
	Keywords []string `json:"keywords"` // messages containing one of these
	// everything else
	Other       string `json:"other"`        // ignore | context (not answered, but kept as background) | questions | all
	SkipForward bool   `json:"skip_forward"` // for questions / all / keywords: exceptions that stay unanswered
	SkipLinks   bool   `json:"skip_links"`
	SkipOthers  bool   `json:"skip_others"` // members talking to each other: replies to and mentions of somebody else
	MinLen      int    `json:"min_len"`
	// photos, files, voice …: only their caption can be read
	Caption    bool   `json:"caption"`
	MediaReply string `json:"media_reply"`
	// never answered
	BlockWords []string `json:"block_words"`
	BlockReply string   `json:"block_reply"`
	BlockUsers []string `json:"block_users"` // @name or numeric id
	// who and how much
	Who        string `json:"who"`       // all | admins | owner
	Commands   string `json:"commands"`  // all | owner
	UserHour   int    `json:"user_hour"` // answers per member and hour, 0 = no limit; the owner is not counted
	GroupDay   int    `json:"group_day"` // answers per group in 24 hours, 0 = no limit
	LimitReply string `json:"limit_reply"`
	// form of the answer
	Quote  bool `json:"quote"`  // as a reply to the question
	Footer bool `json:"footer"` // model and speed under the answer
}

// newTgRules: a newly bound group.
func newTgRules() *tgRules {
	return &tgRules{Mention: true, Reply: true, Keywords: []string{}, Other: "ignore", SkipForward: true, SkipLinks: true, SkipOthers: true, Caption: true,
		BlockWords: []string{}, BlockUsers: []string{}, Who: "all", Commands: "all", Quote: true}
}

// rules of a group. Groups bound before there were rules keep behaving as they did.
func (l *tgLink) rules() *tgRules {
	r := newTgRules()
	if l.RulesRaw != "" && json.Unmarshal([]byte(l.RulesRaw), r) == nil {
		return r
	}
	r = newTgRules()
	r.SkipForward, r.SkipLinks, r.SkipOthers, r.Caption, r.Footer = false, false, false, false, true
	if l.Reply == "all" {
		r.Other = "all"
	}
	if !l.AllowAll {
		r.Who = "owner"
	}
	return r
}

func (r *tgRules) json() string {
	b, _ := json.Marshal(r)
	return string(b)
}

func cleanWords(in []string) ([]string, error) {
	out := []string{}
	for _, w := range in {
		w = strings.TrimSpace(w)
		if w == "" || slices.ContainsFunc(out, func(x string) bool { return strings.EqualFold(x, w) }) {
			continue
		}
		if utf8.RuneCountInString(w) > 100 {
			return nil, errors.New("每个词最多 100 个字")
		}
		out = append(out, w)
	}
	if len(out) > 200 {
		return nil, errors.New("最多 200 个词")
	}
	return out, nil
}

func (r *tgRules) normalize() error {
	for _, l := range []*[]string{&r.Keywords, &r.BlockWords, &r.BlockUsers} {
		w, err := cleanWords(*l)
		if err != nil {
			return err
		}
		*l = w
	}
	for _, s := range []*string{&r.BlockReply, &r.MediaReply, &r.LimitReply} {
		*s = strings.TrimSpace(*s)
		if utf8.RuneCountInString(*s) > 1000 {
			return errors.New("固定回复最多 1000 个字")
		}
	}
	pick := func(v *string, allowed ...string) {
		if !slices.Contains(allowed, *v) {
			*v = allowed[0]
		}
	}
	pick(&r.Other, "ignore", "context", "questions", "all")
	pick(&r.Who, "owner", "all", "admins") // an unknown value must not open the group
	pick(&r.Commands, "owner", "all")
	r.MinLen = min(max(r.MinLen, 0), 1000)
	r.UserHour = min(max(r.UserHour, 0), 10000)
	r.GroupDay = min(max(r.GroupDay, 0), 10000)
	return nil
}

func (r *tgRules) blocksUser(u tgUser) bool {
	id := strconv.FormatInt(u.ID, 10)
	return slices.ContainsFunc(r.BlockUsers, func(b string) bool {
		b = strings.TrimPrefix(b, "@")
		return b == id || u.Username != "" && strings.EqualFold(b, u.Username)
	})
}

// tgIncoming is what the rules look at in a group message (commands are handled before).
type tgIncoming struct {
	Text      string // without the mention of the bot
	Mention   bool
	Reply     bool // to the bot
	ToSomeone bool // a reply to somebody else
	Forwarded bool
	Media     bool
	From      tgUser
}

type tgDecision struct {
	Action string `json:"action"` // answer | context | text (send Reply) | ignore
	Why    string `json:"why"`    // which rule decided; the page translates it
	Reply  string `json:"reply,omitempty"`
}

func (r *tgRules) decide(in tgIncoming) tgDecision {
	if r.blocksUser(in.From) {
		return tgDecision{Action: "ignore", Why: "block_user"}
	}
	addressed := in.Mention && r.Mention || in.Reply && r.Reply
	fixed := func(why, text string) tgDecision {
		if text == "" {
			return tgDecision{Action: "ignore", Why: why}
		}
		return tgDecision{Action: "text", Why: why, Reply: text}
	}
	if in.Media && (in.Text == "" || !r.Caption) {
		if addressed {
			return fixed("media", r.MediaReply)
		}
		return tgDecision{Action: "ignore", Why: "media"}
	}
	d := tgDecision{Action: "answer"}
	switch {
	case in.Mention && r.Mention:
		d.Why = "mention"
	case in.Reply && r.Reply:
		d.Why = "reply"
	case containsWord(in.Text, r.Keywords):
		d.Why = "keyword"
	case r.Other == "all":
		d.Why = "all"
	case r.Other == "questions" && looksLikeQuestion(in.Text):
		d.Why = "question"
	case r.Other == "context":
		d = tgDecision{Action: "context", Why: "context"}
	case r.Other == "questions":
		return tgDecision{Action: "ignore", Why: "no_question"}
	default:
		return tgDecision{Action: "ignore", Why: "other"}
	}
	if containsWord(in.Text, r.BlockWords) {
		if d.Action == "context" {
			return tgDecision{Action: "ignore", Why: "block_word"}
		}
		return fixed("block_word", r.BlockReply)
	}
	if d.Action == "context" || addressed {
		return d
	}
	switch {
	case r.SkipForward && in.Forwarded:
		return tgDecision{Action: "ignore", Why: "forward"}
	case r.SkipOthers && (in.ToSomeone || reOtherMention.MatchString(in.Text)):
		return tgDecision{Action: "ignore", Why: "others"}
	case r.SkipLinks && onlyLinks(in.Text):
		return tgDecision{Action: "ignore", Why: "links"}
	case utf8.RuneCountInString(in.Text) < r.MinLen:
		return tgDecision{Action: "ignore", Why: "short"}
	}
	return d
}

var (
	reOtherMention = regexp.MustCompile(`(^|[^\w.@/])@[A-Za-z]\w{3,}`)
	reLink         = regexp.MustCompile(`(?i)\b(https?://|t\.me/|www\.)\S+`)
)

func onlyLinks(s string) bool {
	return reLink.MatchString(s) && strings.TrimSpace(reLink.ReplaceAllString(s, "")) == ""
}

func containsWord(text string, words []string) bool {
	text = strings.ToLower(text)
	return slices.ContainsFunc(words, func(w string) bool { return w != "" && strings.Contains(text, strings.ToLower(w)) })
}

var reQuestion = regexp.MustCompile(`(?i)[?？]|吗|嗎|怎么|怎麼|怎样|怎樣|为什么|為什麼|为啥|什么|什麼|如何|请问|請問|哪(里|裡|个|個|些|种|種)|多少|是不是|能不能|可不可以|` +
	`(です|ます|でしょう|ません)か|教えて|どう(すれば|やって|して)|なぜ|(나요|까요|습니까|ㅂ니까|인가요)|어떻게|왜 |무엇|` +
	`^(what|how|why|when|where|who|which|can|could|is|are|do|does|did|should|would|will)\b`)

func looksLikeQuestion(s string) bool { return reQuestion.MatchString(reLink.ReplaceAllString(s, "")) }

// cutMention reports whether text mentions the bot (lower-case name) and returns it without the mention.
func cutMention(text, bot string) (bool, string) {
	if bot == "" {
		return false, text
	}
	re := regexp.MustCompile(`(?i)@` + regexp.QuoteMeta(bot) + `\b`)
	if !re.MatchString(text) {
		return false, text
	}
	return true, strings.TrimSpace(re.ReplaceAllString(text, ""))
}

var tgCommands = map[string]bool{"/start": true, "/bind": true, "/help": true, "/new": true, "/reset": true, "/whoami": true, "/models": true, "/model": true, "/prompt": true, "/status": true}

func (u tgUser) name() string {
	if n := strings.TrimSpace(u.FirstName + " " + u.LastName); n != "" {
		return n
	}
	return u.Username
}

const tgRecentMax = 20

// tgRemember keeps an unanswered group message as background for the next question.
func tgRemember(k tgKey, sender, text string) {
	if text == "" {
		return
	}
	if r := []rune(text); len(r) > 300 {
		text = string(r[:300]) + "…"
	}
	tg.mu.Lock()
	defer tg.mu.Unlock()
	list := append(tg.recent[k], sender+"："+text)
	if len(list) > tgRecentMax {
		list = slices.Clone(list[len(list)-tgRecentMax:])
	}
	tg.recent[k] = list
}

const tgMaxBusy = 5 // questions answered at the same time in one group

// tgTake counts one answer against the group's limits. When it returns true, release must be called afterwards.
func (a *App) tgTake(l *tgLink, from int64, owner bool) (release func(), ok bool) {
	k := l.key()
	tg.mu.Lock()
	if tg.busy[k] >= tgMaxBusy {
		tg.mu.Unlock()
		return nil, false
	}
	tg.busy[k]++
	tg.mu.Unlock()
	release = func() {
		tg.mu.Lock()
		if tg.busy[k]--; tg.busy[k] <= 0 {
			delete(tg.busy, k)
		}
		tg.mu.Unlock()
	}
	r := l.Rules
	if !owner && r.UserHour > 0 && !rateOK(fmt.Sprintf("tguser:%v:%d", k, from), r.UserHour, time.Hour) ||
		r.GroupDay > 0 && !rateOK(fmt.Sprintf("tggroup:%v", k), r.GroupDay, 24*time.Hour) {
		release()
		return nil, false
	}
	return release, true
}

type tgMemberCacheEnt struct {
	admin bool
	until time.Time
}

// tgGroupAdmin: the Telegram user is an admin of the group (remembered for five minutes).
func (a *App) tgGroupAdmin(conn tgConn, chat, user int64) bool {
	k := fmt.Sprintf("%d:%d:%d", conn.id, chat, user)
	tg.mu.Lock()
	c, ok := tg.members[k]
	tg.mu.Unlock()
	if ok && time.Now().Before(c.until) {
		return c.admin
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	st, err := a.tgMemberStatus(ctx, conn, chat, user)
	if err != nil {
		return false
	}
	c = tgMemberCacheEnt{st == "creator" || st == "administrator", time.Now().Add(5 * time.Minute)}
	tg.mu.Lock()
	if len(tg.members) > 10000 {
		clear(tg.members)
	}
	tg.members[k] = c
	tg.mu.Unlock()
	return c.admin
}

func (a *App) tgMemberStatus(ctx context.Context, conn tgConn, chat, user int64) (string, error) {
	var m struct {
		Status string `json:"status"`
	}
	err := a.tgCall(ctx, conn.token, "getChatMember", map[string]any{"chat_id": chat, "user_id": user}, &m, 15*time.Second)
	return m.Status, err
}

// hTgTryRules answers "what would happen with this message" for rules that need not be saved yet.
func (a *App) hTgTryRules(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Rules *tgRules `json:"rules"`
		Text  string   `json:"text"`
		Kind  string   `json:"kind"` // plain | mention | reply | to_someone | forward
		Media bool     `json:"media"`
	}
	if err := readJSON(r, &in); err != nil || in.Rules == nil {
		writeErr(w, 400, "参数错误")
		return
	}
	if err := in.Rules.normalize(); err != nil {
		writeCode(w, 400, "tg_rules", err.Error())
		return
	}
	writeJSON(w, 200, in.Rules.decide(tgIncoming{Text: strings.TrimSpace(in.Text), Mention: in.Kind == "mention", Reply: in.Kind == "reply",
		ToSomeone: in.Kind == "to_someone", Forwarded: in.Kind == "forward", Media: in.Media}))
}

// hTgCheck asks Telegram whether the bot is in the group and which messages it receives there.
func (a *App) hTgCheck(w http.ResponseWriter, r *http.Request) {
	l, ok := a.tgOwnLink(r)
	if !ok || !l.isGroup() {
		writeErr(w, 404, "不存在")
		return
	}
	conn := a.tgConnOf(l.BotID)
	ctx, cancel := context.WithTimeout(r.Context(), 25*time.Second)
	defer cancel()
	me, err := a.tgGetMe(ctx, conn.token)
	if err != nil {
		writeCode(w, 502, "tg_"+tgErrKind(err), err.Error())
		return
	}
	st, err := a.tgMemberStatus(ctx, conn, l.ChatID, me.ID)
	if err != nil && tgErrKind(err) == "network" {
		writeCode(w, 502, "tg_network", err.Error())
		return
	}
	in := err == nil && st != "left" && st != "kicked"
	admin := st == "administrator" || st == "creator"
	writeJSON(w, 200, map[string]any{"in_group": in, "admin": admin, "read_all": me.ReadAll, "sees_all": in && (admin || me.ReadAll)})
}
