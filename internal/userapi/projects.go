package userapi

import (
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/http"
	"slices"
	"strconv"

	"github.com/gin-gonic/gin"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/gfs"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/httpx"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oplog"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/project"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenantperm"
)

func projectActor(c *gin.Context) project.Actor {
	return project.Actor{TenantID: tenantID(c), UserID: currentUser(c).ID}
}
func projectResult(c *gin.Context, v any, err error) {
	switch {
	case err == nil:
		httpx.OK(c, v)
	case errors.Is(err, project.ErrIcon):
		httpx.ErrorL(c, 400, project.ErrIcon.Error())
	case errors.Is(err, project.ErrInput):
		httpx.ErrorL(c, 400, project.ErrInput.Error())
	case errors.Is(err, project.ErrConflict):
		httpx.ErrorL(c, 409, project.ErrConflict.Error())
	case errors.Is(err, gfs.ErrNotConfigured), errors.Is(err, gfs.ErrObjectUnavailable):
		httpx.ErrorL(c, 503, "图片存储暂不可用，请检查文件服务配置")
	default:
		fail(c, err)
	}
}
func (a *API) registerProjects(g *gin.RouterGroup) {
	const base = "/tenants/:tid/projects"
	const nodes = base + "/:pid/nodes"
	s := a.deps.Projects
	a.reg(g, "GET", base, tenantperm.ProjectRead, "", func(c *gin.Context) {
		items, err := s.List(c.Request.Context(), projectActor(c))
		projectResult(c, gin.H{"items": items}, err)
	})
	a.reg(g, "GET", base+"/:pid/profile", tenantperm.ProjectRead, "", func(c *gin.Context) {
		pid, ok := parseID(c, c.Param("pid"))
		if !ok {
			return
		}
		p, err := s.ReadProfile(c.Request.Context(), projectActor(c), pid)
		projectResult(c, p, err)
	})
	a.reg(g, "PUT", base+"/:pid/profile", tenantperm.ProjectEdit, "project.profile.update", func(c *gin.Context) {
		pid, ok := parseID(c, c.Param("pid"))
		if !ok {
			return
		}
		id := strconv.FormatInt(pid, 10)
		detail := gin.H{"source": "console", "project_id": id}
		oplog.SetDetail(c, detail)
		if c.GetHeader("X-Workspace-Request") != "1" || c.ContentType() != "application/json" {
			httpx.ErrorL(c, 400, "请在工作台内操作")
			return
		}
		raw, err := io.ReadAll(http.MaxBytesReader(c.Writer, c.Request.Body, 512<<10))
		var fields map[string]json.RawMessage
		if err != nil || json.Unmarshal(raw, &fields) != nil {
			httpx.ErrorL(c, 400, "请求体须为 JSON")
			return
		}
		version, changes, err := project.ParseProfileUpdate(fields)
		if err != nil {
			httpx.ErrorL(c, 400, "请检查项目档案字段和版本，每项最多 4000 字")
			return
		}
		detail["fields"] = slices.Sorted(maps.Keys(changes))
		version, err = s.UpdateProfile(c.Request.Context(), projectActor(c), pid, version, changes)
		projectResult(c, gin.H{"project_id": id, "version": version}, err)
	})
	a.reg(g, "GET", base+"/:pid/icon", tenantperm.ProjectRead, "", func(c *gin.Context) {
		pid, ok := parseID(c, c.Param("pid"))
		if !ok {
			return
		}
		data, err := s.ReadIcon(c.Request.Context(), projectActor(c), pid)
		if err != nil {
			projectResult(c, nil, err)
			return
		}
		kind := http.DetectContentType(data)
		if kind != "image/png" && kind != "image/jpeg" {
			projectResult(c, nil, gfs.ErrObjectUnavailable)
			return
		}
		c.Header("X-Content-Type-Options", "nosniff")
		c.Data(http.StatusOK, kind, data)
	})
	save := func(c *gin.Context) {
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 1<<20)
		var p project.Project
		if !bind(c, &p) {
			return
		}
		p.ID = 0
		if c.Param("pid") != "" {
			var ok bool
			p.ID, ok = parseID(c, c.Param("pid"))
			if !ok {
				return
			}
		}
		err := s.Save(c.Request.Context(), projectActor(c), &p)
		id := strconv.FormatInt(p.ID, 10)
		oplog.SetDetail(c, gin.H{"source": "console", "project_id": id})
		projectResult(c, gin.H{"id": id}, err)
	}
	a.reg(g, "POST", base, tenantperm.ProjectCreate, "project.create", save)
	a.reg(g, "PUT", base+"/:pid", tenantperm.ProjectEdit, "project.edit", save)
	a.reg(g, "PUT", base+"/:pid/members", tenantperm.ProjectAssign, "project.assign", func(c *gin.Context) {
		var p project.Project
		if !bind(c, &p) {
			return
		}
		id, ok := parseID(c, c.Param("pid"))
		if !ok {
			return
		}
		p.ID = id
		oplog.SetDetail(c, gin.H{"source": "console", "project_id": c.Param("pid")})
		projectResult(c, nil, s.Assign(c.Request.Context(), projectActor(c), &p))
	})
	a.reg(g, "GET", nodes, tenantperm.ProjectRead, "", func(c *gin.Context) {
		pid, ok := parseID(c, c.Param("pid"))
		if !ok {
			return
		}
		items, err := s.Nodes(c.Request.Context(), projectActor(c), pid, c.Query("q"))
		projectResult(c, gin.H{"items": items}, err)
	})
	node := func(c *gin.Context) {
		pid, ok := parseID(c, c.Param("pid"))
		if !ok {
			return
		}
		var id int64
		if c.Param("nid") != "" {
			id, ok = parseID(c, c.Param("nid"))
			if !ok {
				return
			}
		}
		ctx, actor := c.Request.Context(), projectActor(c)
		detail := gin.H{"source": "console", "project_id": c.Param("pid"), "node_id": c.Param("nid")}
		oplog.SetDetail(c, detail)
		switch c.Request.Method {
		case http.MethodGet:
			item, err := s.Read(ctx, actor, pid, id)
			projectResult(c, item, err)
		case http.MethodDelete:
			if c.GetHeader("X-Workspace-Request") != "1" {
				httpx.ErrorL(c, 400, "请在工作台内操作")
				return
			}
			version, _ := strconv.Atoi(c.Query("version"))
			projectResult(c, nil, s.DeleteNode(ctx, actor, pid, id, version))
		default:
			c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 15<<20)
			var n project.Node
			if !bind(c, &n) {
				return
			}
			n.ID = id
			err := s.SaveNode(ctx, actor, pid, &n)
			detail["node_id"] = strconv.FormatInt(n.ID, 10)
			projectResult(c, gin.H{"id": detail["node_id"], "version": n.Version}, err)
		}
	}
	a.reg(g, "GET", nodes+"/:nid", tenantperm.ProjectRead, "", node)
	a.reg(g, "POST", nodes, tenantperm.ProjectEdit, "project.node.create", node)
	a.reg(g, "PUT", nodes+"/:nid", tenantperm.ProjectEdit, "project.node.update", node)
	a.reg(g, "DELETE", nodes+"/:nid", tenantperm.ProjectEdit, "project.node.delete", node)
}
