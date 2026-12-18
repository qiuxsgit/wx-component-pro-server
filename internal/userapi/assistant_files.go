package userapi

import (
	"bytes"
	"context"
	"encoding/base64"
	"image"
	"image/jpeg"
	"slices"
	"strconv"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oaedit"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oplog"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/project"
	"golang.org/x/image/draw"
)

var errReference = &oaedit.StageError{Stage: "chat", Code: "material_access"}

func material(pid int64, n project.Node) oaedit.Material {
	return oaedit.Material{Reference: oaedit.Reference{ProjectID: pid, NodeID: n.ID}, Name: n.Name, Kind: n.Kind, Version: n.Version}
}
func (s *assistantSession) references(ctx context.Context, req *oaedit.Request) error {
	refs := req.Assistant.Refs
	if len(refs) == 0 {
		return nil
	}
	projects, err := s.store.List(ctx, s.actor)
	if err != nil {
		return errReference
	}
	trees := map[int64][]project.Node{}
	roots := oaedit.ToolResult{ToolCall: oaedit.ToolCall{Name: "references"}}
	for j, ref := range refs {
		if slices.Contains(refs[:j], ref) {
			return errReference
		}
		i := slices.IndexFunc(projects, func(p project.Project) bool { return p.ID == ref.ProjectID })
		if i < 0 {
			return errReference
		}
		if ref.NodeID == 0 {
			profile, err := s.store.ReadProfile(ctx, s.actor, ref.ProjectID)
			if err != nil {
				return errReference
			}
			roots.Items = append(roots.Items, oaedit.Material{
				Reference: ref, Name: projects[i].Name, Kind: "project",
				Description: projects[i].Description, Profile: profile.NonEmpty(),
			})
			continue
		}
		nodes, ok := trees[ref.ProjectID]
		if !ok {
			nodes, err = s.store.Nodes(ctx, s.actor, ref.ProjectID, "")
			if err != nil {
				return errReference
			}
			trees[ref.ProjectID] = nodes
		}
		idx := slices.IndexFunc(nodes, func(n project.Node) bool { return n.ID == ref.NodeID })
		if idx < 0 {
			return errReference
		}
		roots.Items = append(roots.Items, material(ref.ProjectID, nodes[idx]))
	}
	req.Materials = []oaedit.ToolResult{roots}
	return nil
}
func permitted(refs []oaedit.Reference, nodes []project.Node, pid, id int64) bool {
	return slices.ContainsFunc(refs, func(r oaedit.Reference) bool {
		return r.ProjectID == pid && (r.NodeID == 0 || project.Within(nodes, r.NodeID, id))
	})
}

func (s *assistantSession) Browse(ctx context.Context, c oaedit.ToolCall) (res oaedit.ToolResult, preview string, err error) {
	res.ToolCall = c
	defer func() {
		record := oplog.Record{Actor: s.who, Target: oplog.Target{TenantID: &s.actor.TenantID, AppID: s.app}, Action: "project.ai." + c.Name, RequestID: s.requestID, CreatedAt: time.Now(), Detail: map[string]any{"source": "assistant", "project_id": strconv.FormatInt(c.ProjectID, 10), "node_id": strconv.FormatInt(c.NodeID, 10)}}
		if err == nil {
			record.Result = oplog.ResultSuccess
		}
		save, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
		defer cancel()
		if e := s.logs.Append(save, record); e != nil {
			err = e
		}
	}()
	refs := s.original.Assistant.Refs
	if !slices.ContainsFunc(refs, func(r oaedit.Reference) bool { return r.ProjectID == c.ProjectID }) {
		return res, "", errReference
	}
	nodes, e := s.store.Nodes(ctx, s.actor, c.ProjectID, "")
	if e != nil {
		return res, "", errReference
	}
	allowed := func(id int64) bool { return permitted(refs, nodes, c.ProjectID, id) }
	switch c.Name {
	case "list_files", "search_files":
		res.NameLabel = "浏览项目目录"
		matches := nodes
		if c.Name == "search_files" {
			res.NameLabel = "搜索项目资料"
			matches, e = s.store.Nodes(ctx, s.actor, c.ProjectID, c.Query)
			if e != nil {
				return res, "", errReference
			}
		}
		offset := c.Offset
		for _, n := range matches {
			if !allowed(n.ID) {
				continue
			}
			if offset > 0 {
				offset--
				continue
			}
			if len(res.Items) == 40 {
				res.More = true
				break
			}
			m := material(c.ProjectID, n)
			if allowed(n.ParentID) {
				m.ParentID = n.ParentID
			}
			res.Items = append(res.Items, m)
		}
	case "read_file", "view_image":
		if c.NodeID <= 0 || !allowed(c.NodeID) {
			return res, "", errReference
		}
		n, e := s.store.Read(ctx, s.actor, c.ProjectID, c.NodeID)
		if e != nil {
			return res, "", errReference
		}
		res.Items = []oaedit.Material{material(c.ProjectID, n)}
		res.NameLabel = n.Name
		if n.Kind == "text" && c.Name == "read_file" && n.Text != nil {
			runes := []rune(*n.Text)
			end := min(c.Offset+6000, len(runes))
			res.Text = string(runes[min(c.Offset, end):end])
			res.More = end < len(runes)
		} else if n.Kind == "image" && c.Name == "view_image" && s.original.Assistant.Vision {
			preview, e = projectThumbnail(n.Image)
			if e != nil {
				return res, "", errReference
			}
		} else {
			return res, "", errReference
		}
	default:
		return res, "", errReference
	}
	return res, preview, nil
}

func (s *assistantSession) CheckImages(ctx context.Context, images []oaedit.Attachment) error {
	for _, im := range images {
		if im.After < 1 || im.ProjectID <= 0 || im.NodeID <= 0 {
			return errReference
		}
		nodes, e := s.store.Nodes(ctx, s.actor, im.ProjectID, "")
		if e != nil || !permitted(s.original.Assistant.Refs, nodes, im.ProjectID, im.NodeID) || !slices.ContainsFunc(nodes, func(n project.Node) bool { return n.ID == im.NodeID && n.Kind == "image" && n.Version == im.Version }) {
			return errReference
		}
	}
	return nil
}
func projectThumbnail(data []byte) (string, error) {
	img, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return "", err
	}
	bounds := img.Bounds()
	w, h := bounds.Dx(), bounds.Dy()
	if size := max(w, h); size > 512 {
		dst := image.NewRGBA(image.Rect(0, 0, max(1, w*512/size), max(1, h*512/size)))
		draw.ApproxBiLinear.Scale(dst, dst.Bounds(), img, bounds, draw.Src, nil)
		img = dst
	}
	var buf bytes.Buffer
	if err = jpeg.Encode(&buf, img, &jpeg.Options{Quality: 68}); err != nil {
		return "", err
	}
	return "data:image/jpeg;base64," + base64.StdEncoding.EncodeToString(buf.Bytes()), nil
}

// Recheck every retained result before sending any of it to the next model call.
func (s *assistantSession) Recheck(ctx context.Context, results []oaedit.ToolResult) error {
	trees := map[int64][]project.Node{}
	for _, result := range results {
		for _, item := range result.Items {
			nodes, ok := trees[item.ProjectID]
			if !ok {
				var err error
				nodes, err = s.store.Nodes(ctx, s.actor, item.ProjectID, "")
				if err != nil {
					return errReference
				}
				trees[item.ProjectID] = nodes
			}
			if !permitted(s.original.Assistant.Refs, nodes, item.ProjectID, item.NodeID) {
				return errReference
			}
			if item.NodeID != 0 && !slices.ContainsFunc(nodes, func(n project.Node) bool { return n.ID == item.NodeID && n.Version == item.Version }) {
				return errReference
			}
		}
	}
	return nil
}
