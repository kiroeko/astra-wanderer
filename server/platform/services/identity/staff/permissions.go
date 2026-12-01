// Package staff owns operator permission and staff account state.
package staff

import (
	"maps"
	"slices"

	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
)

var permissionMinimums = map[string]identity.Role{
	"accounts.read": identity.Moderator, "accounts.ban": identity.Moderator,
	"accounts.identity": identity.Operator, "accounts.social.read": identity.Operator, "accounts.social.write": identity.Operator,
	"accounts.identity.unlink": identity.Admin, "accounts.sessions.revoke": identity.Operator,
	"accounts.sessions.read": identity.Operator, "accounts.sessions.disconnect": identity.Operator,
	"accounts.profile.write": identity.Operator,
	"accounts.role":          identity.Admin, "accounts.mfa": identity.Admin, "accounts.password": identity.Admin,
	"accounts.export": identity.Admin, "accounts.delete": identity.Admin, "accounts.import": identity.Admin,
	"accounts.create": identity.Admin,
	"staff.manage":    identity.Admin,
	"notes.read":      identity.Operator, "notes.write": identity.Operator, "notes.delete": identity.Operator,
	"characters.read": identity.Operator, "characters.grant": identity.Admin, "characters.reconcile": identity.Admin, "characters.ledger.annotate": identity.Operator,
	"rewards.read": identity.Operator, "rewards.retry": identity.Admin,
	"purchases.read": identity.Operator, "purchases.reconcile": identity.Admin, "purchases.refund": identity.Admin,
	"rooms.read": identity.Moderator, "rooms.kick": identity.Moderator, "rooms.close": identity.Operator,
	"rooms.resolve": identity.Admin,
	"rooms.listing": identity.Operator, "rooms.admission": identity.Operator, "rooms.inspect": identity.Operator, "nodes.drain": identity.Operator, "nodes.placement": identity.Operator,
	"metrics.read": identity.Operator, "hosts.config": identity.Operator, "hosts.profile": identity.Admin, "audit.read": identity.Operator, "chat.read": identity.Moderator, "chat.delete": identity.Moderator,
	"chat.private": identity.Operator, "chat.purge": identity.Operator,
	"guilds.read": identity.Operator, "guilds.write": identity.Operator, "guilds.delete": identity.Admin, "guilds.export": identity.Admin,
	"seasons.read": identity.Moderator, "seasons.write": identity.Operator,
	"tournaments.read": identity.Operator, "tournaments.write": identity.Operator,
	"rankings.read": identity.Operator, "rankings.write": identity.Admin, "rankings.delete": identity.Admin,
	"configs.read": identity.Operator, "configs.write": identity.Operator,
	"segments.read": identity.Operator,
	"runtime.read":  identity.Operator, "runtime.write": identity.Operator,
	"storage.read": identity.Operator, "storage.write": identity.Admin, "storage.delete": identity.Admin,
	"storage.import":   identity.Admin,
	"storage.moderate": identity.Moderator, "storage.grants": identity.Admin,
	"announcements.read": identity.Operator, "announcements.send": identity.Admin,
	"notifications.read": identity.Operator, "notifications.delete": identity.Admin,
	"notifications.send_online": identity.Admin,
	"acl.manage":                identity.Admin,
	"operations.read":           identity.Operator, "operations.invoke": identity.Operator, "operations.mutate": identity.Operator,
	"analytics.read": identity.Operator,
}

var permissionKeys = slices.Sorted(maps.Keys(permissionMinimums))

// KnownPermission checks the shared catalogue when binding routes and operation hooks.
func KnownPermission(permission string) bool {
	_, known := permissionMinimums[permission]
	return known
}
