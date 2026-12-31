package app

import "strings"

const (
	SessionCookieName = "airu_session"

	RoleOrgAdmin = "org_admin"

	PermConfigRead  = "config:read"
	PermConfigWrite = "config:write"
	PermKeys        = "keys:manage"
	PermAudit       = "audit:read"
	PermBilling     = "billing:read"
	PermReports     = "reports:manage"
	PermUsers       = "users:manage"
	PermSuper       = "super:manage"
	PermCacheAdmin  = "cache:manage"
	PermTenant      = "tenant:manage"
)

var knownPermissions = []string{
	PermConfigRead, PermConfigWrite, PermKeys, PermAudit, PermBilling, PermReports, PermUsers, PermSuper, PermCacheAdmin, PermTenant,
}

func normalizeLocalRole(role string) string {
	switch strings.ToLower(strings.TrimSpace(role)) {
	case RoleSuperuser, "super":
		return RoleSuperuser
	case RoleAdmin:
		return RoleAdmin
	case RoleOrgAdmin:
		return RoleOrgAdmin
	default:
		return RoleViewer
	}
}

func normalizePermissionList(list []string) []string {
	out := make([]string, 0, len(list))
	seen := map[string]bool{}
	for _, p := range list {
		p = strings.ToLower(strings.TrimSpace(p))
		if p == "" || seen[p] {
			continue
		}
		seen[p] = true
		out = append(out, p)
	}
	return out
}

func validatePermissionList(list []string) ([]string, string) {
	out := normalizePermissionList(list)
	for _, p := range out {
		if p == "*" {
			continue
		}
		ok := false
		for _, k := range knownPermissions {
			if p == k {
				ok = true
				break
			}
		}
		if !ok {
			return nil, "未知权限：" + p + "（可选：" + strings.Join(knownPermissions, ", ") + "，或 *）"
		}
	}
	return out, ""
}

func roleBasePermissions(role string) []string {
	switch role {
	case RoleSuperuser:
		return append([]string{"*"}, knownPermissions...)
	case RoleAdmin:
		return []string{PermConfigRead, PermConfigWrite, PermKeys, PermAudit, PermBilling, PermReports, PermCacheAdmin}
	case RoleOrgAdmin:
		return []string{PermConfigRead, PermKeys, PermAudit, PermBilling, PermReports, PermTenant}
	default:
		return []string{PermConfigRead}
	}
}

func effectivePermissions(id AuthIdentity) []string {
	out := roleBasePermissions(id.Role)
	seen := map[string]bool{}
	for _, p := range out {
		seen[p] = true
	}
	for _, p := range normalizePermissionList(id.Permissions) {
		if !seen[p] {
			seen[p] = true
			out = append(out, p)
		}
	}
	return out
}

// identityHasPerm reports whether the identity holds a permission. Tenant-scoped users (org_admin or
// users bound to an org) never receive global config-write, user-management or superuser permissions.
func identityHasPerm(id AuthIdentity, perm string) bool {
	if id.Role == RoleSuperuser {
		return true
	}
	if id.Org != "" && (perm == PermConfigWrite || perm == PermUsers || perm == PermSuper) && id.Role != RoleSuperuser {
		if id.Role != RoleAdmin && id.Role != RoleOrgAdmin {
			// custom org-scoped permission list cannot escalate to global admin capabilities
			return false
		}
		if id.Role == RoleOrgAdmin {
			return false
		}
	}
	allowed := false
	for _, p := range effectivePermissions(id) {
		if p == "*" || p == perm {
			allowed = true
			break
		}
	}
	if !allowed {
		return false
	}
	if id.Org != "" && (perm == PermUsers || perm == PermSuper) && id.Role != RoleSuperuser {
		return false
	}
	return true
}

func roleLabelZh(role string) string {
	switch role {
	case RoleSuperuser:
		return "超级用户"
	case RoleAdmin:
		return "管理员"
	case RoleOrgAdmin:
		return "租户管理员"
	}
	return "访客"
}
