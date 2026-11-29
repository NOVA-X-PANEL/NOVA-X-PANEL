// @ts-nocheck — vendored from Heimdall-Panel (upstream pg-ui); keep byte-compatible with upstream.
type PermissionValue = boolean | string | number | { scope?: unknown } | null | undefined
type PermissionMap = Record<string, Record<string, PermissionValue>>

const RESOURCE_ALIASES: Record<string, string[]> = {
  roles: ['roles', 'admin_roles'],
  admin_roles: ['admin_roles', 'roles'],
  clients: ['users'],
  openvpn: ['openvpn', 'open_vpn'],
}

const ACTION_ALIASES: Record<string, string[]> = {
  view: ['view', 'read'],
  read: ['read', 'view'],
  // The Go readers accept these four spellings for one grant (the owner role
  // document itself uses viewSimpleList), so the browser must resolve them too or
  // a role can pass the API gate and still be hidden in the menu.
  viewSimple: ['viewSimple', 'read_simple', 'readSimple', 'viewSimpleList'],
  read_simple: ['read_simple', 'viewSimple', 'readSimple', 'viewSimpleList'],
  viewGeneral: ['viewGeneral', 'read_general'],
  read_general: ['read_general', 'viewGeneral'],
  resetUsage: ['resetUsage', 'reset_usage'],
  reset_usage: ['reset_usage', 'resetUsage'],
  revokeSubscription: ['revokeSubscription', 'revoke_sub'],
  revoke_sub: ['revoke_sub', 'revokeSubscription'],
  activateNextPlan: ['activateNextPlan', 'activate_next_plan'],
  activate_next_plan: ['activate_next_plan', 'activateNextPlan'],
  adminFilter: ['adminFilter', 'admin_filter'],
  admin_filter: ['admin_filter', 'adminFilter'],
  setOwner: ['setOwner', 'set_owner'],
  set_owner: ['set_owner', 'setOwner'],
  updateCore: ['updateCore', 'update_core'],
  update_core: ['update_core', 'updateCore'],
  viewStatistics: ['viewStatistics', 'stats'],
  stats: ['stats', 'viewStatistics'],
  viewLogs: ['viewLogs', 'logs'],
  logs: ['logs', 'viewLogs'],
}

type RoutePermission = {
  resource: string
  action: string
}

// A route opens when any listed permission is granted. The two lists that a
// "simple read" role is meant to reach also accept read_simple: gating them on
// the full read alone hid the Inbounds page from the seeded Operator role, whose
// role document grants exactly that.
const ROUTE_PERMISSIONS: Record<string, RoutePermission[]> = {
  '/': [{ resource: 'system', action: 'read' }],
  '/inbounds': [
    { resource: 'inbounds', action: 'read' },
    { resource: 'inbounds', action: 'read_simple' },
  ],
  '/clients': [
    { resource: 'users', action: 'read' },
    { resource: 'users', action: 'read_simple' },
  ],
  '/groups': [
    { resource: 'groups', action: 'read' },
    { resource: 'groups', action: 'read_simple' },
  ],
  '/nodes': [
    { resource: 'nodes', action: 'read' },
    { resource: 'nodes', action: 'read_simple' },
  ],
  '/nova-tunnel': [{ resource: 'system', action: 'read' }],
  '/tunnel': [{ resource: 'system', action: 'read' }],
  '/hashem': [{ resource: 'system', action: 'read' }],
  '/admins': [
    { resource: 'admins', action: 'read' },
    { resource: 'admins', action: 'read_simple' },
  ],
  // Reachable by any account the owner granted API access to. It is gated on
  // that flag rather than a resource permission below, because the point of the
  // page is a limited admin managing its own token without needing admins.read —
  // which is exactly the permission an operator does not have.
  '/my-api': [],
  '/admin-roles': [
    { resource: 'admin_roles', action: 'read' },
    { resource: 'admin_roles', action: 'read_simple' },
  ],
  '/outbound': [{ resource: 'outbounds', action: 'read' }],
  '/routing': [{ resource: 'routing', action: 'read' }],
  '/settings': [{ resource: 'settings', action: 'read' }],
  '/xray': [
    { resource: 'cores', action: 'read' },
    { resource: 'cores', action: 'read_simple' },
  ],
  '/hosts': [{ resource: 'hosts', action: 'read' }],
  '/openvpn': [
    { resource: 'openvpn', action: 'read' },
    { resource: 'openvpn', action: 'read_simple' },
    { resource: 'openvpn', action: 'view' },
  ],
  '/openconnect': [
    { resource: 'openconnect', action: 'read' },
    { resource: 'openconnect', action: 'read_simple' },
    { resource: 'openconnect', action: 'view' },
  ],
  '/l2tp': [
    { resource: 'l2tp', action: 'read' },
    { resource: 'l2tp', action: 'read_simple' },
    { resource: 'l2tp', action: 'view' },
  ],
}

const FALLBACK_ROUTE = '/api-docs'

function unique(values: string[]) {
  return [...new Set(values.filter(Boolean))]
}

function resourceKeys(resource: string) {
  return unique([resource, ...(RESOURCE_ALIASES[resource] || [])])
}

function actionKeys(action: string) {
  return unique([action, ...(ACTION_ALIASES[action] || [])])
}

function asRecord(value: unknown): Record<string, unknown> {
  return value && typeof value === 'object' && !Array.isArray(value) ? (value as Record<string, unknown>) : {}
}

function parseMaybeJSON(value: unknown): unknown {
  if (typeof value !== 'string') return value
  const trimmed = value.trim()
  if (!trimmed || (!trimmed.startsWith('{') && !trimmed.startsWith('['))) return value
  try {
    return JSON.parse(trimmed) as unknown
  } catch {
    return value
  }
}

function permissionsOf(value: unknown): PermissionMap {
  const root = asRecord(value)
  const role = asRecord(root.role)
  const candidates = [
    role.permissions,
    role.permissions_json,
    role.permissionsJSON,
    root.permissions,
    root.permissions_json,
    root.permissionsJSON,
    root.rolePermissions,
  ]

  for (const candidate of candidates) {
    const parsed = parseMaybeJSON(candidate)
    if (parsed && typeof parsed === 'object' && !Array.isArray(parsed)) {
      return parsed as PermissionMap
    }
  }

  return {}
}

function permissionValueAllowed(value: PermissionValue): boolean {
  if (value === true) return true
  if (value === false || value == null) return false
  if (typeof value === 'number') return value !== 0
  if (typeof value === 'string') {
    const normalized = value.trim().toLowerCase()
    return ['true', 'yes', '1', 'own', 'all', '2'].includes(normalized)
  }
  if (typeof value === 'object') {
    return permissionValueAllowed((value as { scope?: PermissionValue }).scope)
  }
  return false
}

function permissionValueScopeAll(value: PermissionValue): boolean {
  if (value === true) return true
  if (value === false || value == null) return false
  if (typeof value === 'number') return value === 2
  if (typeof value === 'string') {
    const normalized = value.trim().toLowerCase()
    return normalized === 'all' || normalized === '2' || normalized === 'true' || normalized === 'yes'
  }
  if (typeof value === 'object') {
    return permissionValueScopeAll((value as { scope?: PermissionValue }).scope)
  }
  return false
}

function findPermissionValue(admin: unknown, resource: string, action: string): PermissionValue {
  const permissions = permissionsOf(admin)
  for (const resourceKey of resourceKeys(resource)) {
    const section = permissions[resourceKey]
    if (!section || typeof section !== 'object') continue
    for (const actionKey of actionKeys(action)) {
      if (Object.prototype.hasOwnProperty.call(section, actionKey)) {
        return section[actionKey]
      }
    }
  }
  return undefined
}

/**
 * Whether the account may hold its own API token. The owner always may; anyone
 * else needs the grant the owner sets on the admin form.
 */
export function hasApiAccess(value: unknown): boolean {
  if (isOwner(value)) return true
  const root = asRecord(value)
  return Boolean(root.api_access ?? root.apiAccess)
}

export function isOwner(value: unknown): boolean {
  const root = asRecord(value)
  const role = asRecord(root.role)
  return Boolean(
    role.is_owner ||
      role.owner_role ||
      role.ownerRole ||
      role.slug === 'owner' ||
      root.roleSlug === 'owner' ||
      root.is_owner ||
      root.ownerRole ||
      root.slug === 'owner',
  )
}

export function roleLabel(value: unknown): string {
  if (typeof value === 'string') return value
  const root = asRecord(value)
  const role = asRecord(root.role)
  return String(role.name || root.roleName || root.name || 'Admin')
}

export function hasPermission(admin: unknown, resource: string, action: string): boolean {
  if (isOwner(admin)) return true
  return permissionValueAllowed(findPermissionValue(admin, resource, action))
}

export function hasScopeAll(admin: unknown, resource: string, action: string): boolean {
  if (isOwner(admin)) return true
  return permissionValueScopeAll(findPermissionValue(admin, resource, action))
}

export function canReadResourcePage(admin: unknown, resource: string): boolean {
  return (
    hasPermission(admin, resource, 'read') ||
    hasPermission(admin, resource, 'view') ||
    hasPermission(admin, resource, 'read_simple')
  )
}

function routeKey(pathname: string) {
  const path = pathname.split('?')[0].split('#')[0].replace(/\/+$/, '') || '/'
  if (path === '/api-docs') return '/api-docs'
  if (path.startsWith('/settings')) return '/settings'
  if (path.startsWith('/xray')) return '/xray'
  if (path.startsWith('/outbound')) return '/outbound'
  if (path.startsWith('/routing')) return '/routing'
  if (path.startsWith('/admin-roles')) return '/admin-roles'
  if (path.startsWith('/inbounds')) return '/inbounds'
  if (path.startsWith('/clients')) return '/clients'
  if (path.startsWith('/groups')) return '/groups'
  if (path.startsWith('/nodes')) return '/nodes'
  if (path.startsWith('/my-api')) return '/my-api'
  if (path.startsWith('/admins')) return '/admins'
  if (path.startsWith('/hosts')) return '/hosts'
  if (path.startsWith('/nova-tunnel')) return '/nova-tunnel'
  if (path.startsWith('/tunnel')) return '/nova-tunnel'
  if (path.startsWith('/hashem')) return '/nova-tunnel'
  if (path.startsWith('/telegram-shop')) return '/telegram-shop'
  return path
}

export function hasTelegramShopAccess(admin: unknown): boolean {
  if (isOwner(admin)) return true
  const root = asRecord(admin)
  return Boolean(root.telegram_shop_access || root.telegramShopAccess)
}

export function canAccessRoute(admin: unknown, pathname: string): boolean {
  const key = routeKey(pathname)
  if (key === '/api-docs') return true
  if (key === '/my-api') return hasApiAccess(admin)
  if (key === '/nova-tunnel' || key === '/tunnel' || key === '/hashem') return isOwner(admin)
  if (key === '/telegram-shop') return hasTelegramShopAccess(admin)
  const requirements = ROUTE_PERMISSIONS[key]
  if (!requirements) return true
  return requirements.some(req => hasPermission(admin, req.resource, req.action))
}

export function firstAllowedRoute(admin: unknown): string {
  const orderedRoutes = ['/', '/inbounds', '/clients', '/groups', '/nodes', '/nova-tunnel', '/telegram-shop', '/admins', '/admin-roles', '/outbound', '/routing', '/settings', '/xray', '/hosts', '/my-api']
  return orderedRoutes.find(route => canAccessRoute(admin, route)) || FALLBACK_ROUTE
}
