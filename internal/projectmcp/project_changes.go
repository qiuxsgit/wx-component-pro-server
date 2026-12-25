package projectmcp

import (
	"context"
	"encoding/json"
	"slices"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/project"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenant"
)

func retainUnmanaged(current, next []string, token project.Token) []string {
	result := []string{}
	for _, app := range current {
		if !token.AllowsAppID(app) {
			result = append(result, app)
		}
	}
	return append(result, next...)
}

func projectChange(ctx context.Context, s *project.Store, i project.Identity, name string, raw json.RawMessage) (any, error) {
	var in struct {
		ID                int64 `json:"project_id,string"`
		Version           int
		Name, Description *string
		Members           []string `json:"member_ids"`
		Apps              []string `json:"appids"`
	}
	if json.Unmarshal(raw, &in) != nil {
		return nil, project.ErrInput
	}
	var p project.Project
	create := name == "create_project"
	if !create {
		if in.ID <= 0 || in.Version <= 0 || !i.Allows(in.ID, false) {
			return nil, tenant.ErrForbidden
		}
		list, err := s.List(ctx, i.Actor)
		if err != nil {
			return nil, err
		}
		idx := slices.IndexFunc(list, func(p project.Project) bool { return p.ID == in.ID })
		if idx < 0 {
			return nil, tenant.ErrForbidden
		}
		p = list[idx]
		if p.Version != in.Version {
			return nil, project.ErrConflict
		}
		p.MemberIDs = nil
	}
	var err error
	switch name {
	case "create_project", "update_project":
		if (create && in.Name == nil) || (in.Name == nil && in.Description == nil) {
			return nil, project.ErrInput
		}
		if in.Name != nil {
			p.Name = *in.Name
		}
		if in.Description != nil {
			p.Description = *in.Description
		}
		p.AppIDs = nil
		err = s.Save(ctx, i.Actor, &p)
	case "set_project_authorizers":
		if in.Apps == nil {
			return nil, project.ErrInput
		}
		p.AppIDs = retainUnmanaged(p.AppIDs, in.Apps, i.Token)
		err = s.Save(ctx, i.Actor, &p)
	case "assign_project_members":
		if in.Members == nil {
			return nil, project.ErrInput
		}
		p.MemberIDs = in.Members
		err = s.Assign(ctx, i.Actor, &p)
	default:
		return nil, tenant.ErrForbidden
	}
	if err != nil {
		return nil, err
	}
	return map[string]any{"project_id": id(p.ID), "version": in.Version + 1}, nil
}
