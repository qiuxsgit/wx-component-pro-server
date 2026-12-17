package userapi

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/cache"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oaedit"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oplog"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/project"
	"github.com/gin-gonic/gin"
)

var errSession = errors.New("问题已失效、已回答或文章已修改，请重新发起")

type assistantSession struct {
	cache                 cache.Cache
	scope                 string
	prompts               oaedit.PromptSnapshot
	original              oaedit.Request
	actor                 project.Actor
	store                 *project.Store
	logs                  oplog.Writer
	who                   oplog.Actor
	app, requestID        string
	resumeKey, resumeData string
}

type pendingQuestion struct {
	Hash      [32]byte
	Prompts   oaedit.PromptSnapshot
	Turns     []oaedit.AssistantTurn
	Questions []oaedit.Question
	Refs      []oaedit.Reference
}

func fingerprint(req oaedit.Request) [32]byte {
	in := *req.Assistant
	in.Refs = nil
	in.TaskID = ""
	in.Answers = nil
	req.Assistant = &in
	req.Turns = nil
	req.Materials = nil
	data, _ := json.Marshal(req)
	return sha256.Sum256(data)
}
func (s *assistantSession) key(id string) string { return "wxcp:assistant:" + s.scope + ":" + id }

func (s *assistantSession) Pause(ctx context.Context, qs []oaedit.Question) (string, error) {
	return s.pause(ctx, s.original, qs)
}
func (s *assistantSession) pause(ctx context.Context, req oaedit.Request, qs []oaedit.Question) (string, error) {
	id := rand.Text()
	b, err := json.Marshal(pendingQuestion{fingerprint(req), s.prompts, req.Turns, qs, req.Assistant.Refs})
	if err != nil {
		return "", err
	}
	return id, s.cache.Set(ctx, s.key(id), string(b), 30*time.Minute)
}
func validAnswers(qs []oaedit.Question, answers []oaedit.Answer) bool {
	if len(qs) != len(answers) {
		return false
	}
	for idx, q := range qs {
		a := answers[idx]
		if a.ID != q.ID {
			return false
		}
		if q.Kind == "access" {
			if len(a.Selected) != 1 || a.Text != "" || !slices.Contains([]string{"allow", "deny"}, a.Selected[0]) {
				return false
			}
			continue
		}
		if len(a.Selected) == 0 && strings.TrimSpace(a.Text) == "" || q.Kind != "multiple" && len(a.Selected) > 1 {
			return false
		}
		for i, id := range a.Selected {
			if slices.Contains(a.Selected[:i], id) || !slices.ContainsFunc(q.Options, func(o oaedit.Option) bool { return o.ID == id }) {
				return false
			}
		}
	}
	return true
}
func (s *assistantSession) resume(ctx context.Context, req *oaedit.Request) error {
	in := req.Assistant
	key := s.key(in.TaskID)
	data, ok, err := s.cache.Get(ctx, key)
	if err != nil {
		return err
	}
	var pending pendingQuestion
	if !ok || json.Unmarshal([]byte(data), &pending) != nil || pending.Hash != fingerprint(*req) || !validAnswers(pending.Questions, in.Answers) {
		return errSession
	}
	expand := pending.Questions[0].Kind == "access" && in.Answers[0].Selected[0] == "allow"
	if expand {
		if len(in.Refs) <= len(pending.Refs) || !slices.Equal(in.Refs[:len(pending.Refs)], pending.Refs) {
			return errSession
		}
	} else if !slices.Equal(in.Refs, pending.Refs) {
		return errSession
	}
	req.Turns = append(pending.Turns, oaedit.AssistantTurn{Questions: pending.Questions, Answers: in.Answers})
	if err = oaedit.Validate(*req); err != nil {
		return err
	}
	ok, err = s.cache.CompareAndSwap(ctx, key, data, "preparing")
	if err != nil {
		return err
	}
	if !ok {
		return errSession
	}
	s.resumeKey, s.resumeData = key, data
	s.prompts = pending.Prompts
	return nil
}

func (s *assistantSession) finishResume(ctx context.Context, started bool) error {
	if s.resumeKey == "" {
		return nil
	}
	value := s.resumeData
	if started {
		value = ""
	}
	ok, err := s.cache.CompareAndSwap(ctx, s.resumeKey, "preparing", value)
	if err != nil {
		return err
	}
	if started && !ok {
		return errSession
	}
	return nil
}
func (a *API) prepareAssistant(c *gin.Context, req *oaedit.Request, runtime *oaedit.AgentRuntime) error {
	in := req.Assistant
	if req.Operation != "chat" || in.Conversation == "" || in.Article == "" || in.Revision == "" || len(in.Refs) > 64 ||
		(in.Manual != "" && !slices.Contains(req.Skills, in.Manual)) || len(in.TaskID) > 64 || in.TaskID == "" && len(in.Answers) > 0 {
		return errSession
	}
	actor := projectActor(c)
	s := &assistantSession{cache: a.deps.Cache, actor: actor, who: tenantActor(currentUser(c)), app: c.Param("appid"), requestID: c.GetHeader("X-Request-ID"), store: a.deps.Projects, logs: a.deps.Oplog,
		scope: fmt.Sprintf("%d:%d:%s", actor.TenantID, actor.UserID, c.Param("appid")), prompts: runtime.Prompts}
	ctx := c.Request.Context()
	if err := s.references(ctx, req); err != nil {
		return err
	}
	if in.TaskID != "" {
		if err := s.resume(ctx, req); err != nil {
			return err
		}
		runtime.Prompts = s.prompts
	}
	in.TaskID = ""
	in.Answers = nil
	req.Tools = s
	s.original = *req
	return oaedit.Validate(*req)
}
