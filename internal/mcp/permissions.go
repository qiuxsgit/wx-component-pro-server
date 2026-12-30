package mcp

import "slices"

const (
	readAI               = "ai.read"
	writeAI              = "ai.write"
	deleteAI             = "ai.delete"
	readPricing          = "pricing.read"
	writePricing         = "pricing.write"
	readImage            = "image.read"
	readImageAccess      = "image.access.read"
	writeImage           = "image.write"
	readAgentDiagnostics = "ai.diagnose"
	readStatus           = "platform.read"
	readCustomers        = "customer.read"
	readAuthorizers      = "authorizer.read"
	readCallbacks        = "callback.read"
	decryptCallbacks     = "callback.decrypt"
	readTokens           = "token.read"
	readCosts            = "cost.read"
	readSystem           = "system.read"
	readMCPAudit         = "mcp.audit"
)

func prerequisites(key string) []string {
	if key == readAgentDiagnostics {
		return []string{readAI}
	}
	return []string{}
}

func (d toolDefinition) allowed(grants []string) bool {
	if !slices.Contains(grants, d.permission) {
		return false
	}
	for _, required := range prerequisites(d.permission) {
		if !slices.Contains(grants, required) {
			return false
		}
	}
	return true
}

func (d toolDefinition) writesConfig() bool {
	switch d.permission {
	case writeAI, deleteAI, writePricing, writeImage:
		return true
	}
	return false
}

func validPermissions(grants []string) bool {
	options := permissionOptions()
	seen := make(map[string]bool, len(grants))
	for _, key := range grants {
		if seen[key] || !slices.ContainsFunc(options, func(p PermissionOption) bool { return p.Key == key }) {
			return false
		}
		seen[key] = true
	}
	return true
}

type PermissionOption struct {
	Group    string   `json:"group"`
	Label    string   `json:"label"`
	Key      string   `json:"key"`
	Requires []string `json:"requires"`
	Tools    []string `json:"tools"`
}

func permissionOptions() []PermissionOption {
	options := []PermissionOption{
		{Group: "平台与客户", Label: "查看平台状态", Key: readStatus},
		{Group: "平台与客户", Label: "查看客户与工作空间", Key: readCustomers},
		{Group: "平台与客户", Label: "查看授权方与对账差异", Key: readAuthorizers},
		{Group: "平台与客户", Label: "查看回调摘要", Key: readCallbacks},
		{Group: "平台与客户", Label: "解码回调详情（脱敏）", Key: decryptCallbacks},
		{Group: "平台与客户", Label: "查看微信令牌审计", Key: readTokens},
		{Group: "AI 与费用", Label: "读取 Agent 和模型配置", Key: readAI},
		{Group: "AI 与费用", Label: "编辑 Agent 和提示词", Key: writeAI},
		{Group: "AI 与费用", Label: "删除未引用的提示词", Key: deleteAI},
		{Group: "AI 与费用", Label: "诊断 Agent 和查看提示词历史", Key: readAgentDiagnostics},
		{Group: "AI 与费用", Label: "查看模型定价与倍率", Key: readPricing},
		{Group: "AI 与费用", Label: "修改模型定价与倍率", Key: writePricing},
		{Group: "AI 与费用", Label: "查看全局生图模型", Key: readImage},
		{Group: "AI 与费用", Label: "查看生图请求详情（含完整提示词）", Key: readImageAccess},
		{Group: "AI 与费用", Label: "切换全局生图模型", Key: writeImage},
		{Group: "AI 与费用", Label: "查看点数与成本", Key: readCosts},
		{Group: "系统管理", Label: "查看系统配置", Key: readSystem},
		{Group: "系统管理", Label: "查看 MCP 令牌与审计", Key: readMCPAudit},
	}
	for _, a := range approvalActions {
		options = append(options, PermissionOption{Group: "需要本人确认", Label: a.label, Key: a.name})
	}
	return options
}

func PlatformPermissions() []PermissionOption {
	options := permissionOptions()
	defs := platformTools(nil, nil, nil, nil)
	for i, o := range options {
		options[i].Requires = prerequisites(o.Key)
		for _, d := range defs {
			if d.permission == o.Key {
				options[i].Tools = append(options[i].Tools, d.name)
			}
		}
	}
	return options
}
