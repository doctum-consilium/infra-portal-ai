// Types et appels de l'API du portail. Les noms suivent le JSON du backend Go.

export type ParamType = "string" | "integer" | "bool";
export type ParamValue = string | number | boolean;
export type Params = Record<string, ParamValue>;

export interface Param {
  name: string;
  title: string;
  description?: string;
  type: ParamType;
  required: boolean;
  default?: ParamValue;
  enum?: string[];
  pattern?: string;
  min?: number;
  max?: number;
}

export interface Module {
  name: string;
  title: string;
  description: string;
  version: string;
  kind: "terraform" | "manifests";
  params: Param[];
  available: boolean;
  // reason : pourquoi le module est indisponible sur ce portail.
  reason?: string;
}

export interface Info {
  dry_run: boolean;
  llm_mode: string;
  gitops: boolean;
  argocd: boolean;
  cluster: boolean;
  allow_destroy: boolean;
  token_ttl_seconds: number;
  // require_user : l'identité vient du proxy d'authentification.
  require_user?: boolean;
}

export interface Me {
  user: string;
  authenticated: boolean;
}

export interface Step {
  name: string;
  ok: boolean;
  output?: string;
  duration_ms: number;
}

export interface Finding {
  source: string;
  rule: string;
  severity: "bloquant" | "avertissement";
  message: string;
  resource?: string;
}

export type Status =
  | "refusee"
  | "echec"
  | "bloquee"
  | "sans_changement"
  | "dry_run"
  | "attente_approbation"
  | "rejetee"
  | "appliquee"
  | "echec_application";

export interface PortalRequest {
  id: string;
  created_at: string;
  requester: string;
  source: string;
  prompt?: string;
  module: string;
  module_version?: string;
  kind?: string;
  params: Params | null;
  stack_key?: string;
  status: Status;
  errors?: string[];
  steps?: Step[];
  code?: Record<string, string>;
  diff?: string;
  summary: { add: number; change: number; destroy: number };
  findings: Finding[];
  blocking: boolean;
  destructive: boolean;
  fingerprint?: string;
  token_expires_at?: string;
  rollback_of?: string;
  rolled_back_by?: string;
  decision?: { by: string; at: string; action: string };
  commit?: string;
  sync?: string;
  apply_output?: string;
}

// Planned : la demande et, une seule fois, son jeton de confirmation.
export interface Planned {
  request: PortalRequest;
  token?: string;
}

export interface Interpretation {
  module: string;
  params: Params;
  valid: boolean;
  errors?: string[];
}

export interface AuditEntry {
  id: string;
  ts: string;
  actor: string;
  action: string;
  request_id?: string;
  outcome: string;
  detail?: Record<string, unknown>;
}

export class ApiError extends Error {
  status: number;
  constructor(status: number, message: string) {
    super(message);
    this.status = status;
  }
}

async function call<T>(method: string, path: string, user: string, body?: unknown): Promise<T> {
  const headers: Record<string, string> = { Accept: "application/json" };
  if (user) headers["X-Forwarded-User"] = user;
  if (body !== undefined) headers["Content-Type"] = "application/json";
  const response = await fetch(path, {
    method,
    headers,
    body: body === undefined ? undefined : JSON.stringify(body),
  });
  const data: unknown = await response.json().catch(() => ({}));
  if (!response.ok) {
    const message = (data as { error?: string }).error ?? `Erreur ${response.status}`;
    throw new ApiError(response.status, message);
  }
  return data as T;
}

export const api = {
  info: (user: string) => call<Info>("GET", "/api/info", user),
  me: () => call<Me>("GET", "/api/me", ""),
  catalog: (user: string) => call<Module[]>("GET", "/api/catalog", user),
  interpret: (user: string, text: string) => call<Interpretation>("POST", "/api/interpret", user, { text }),
  submit: (user: string, module: string, params: Params, prompt?: string) =>
    call<Planned>("POST", "/api/requests", user, {
      module,
      params,
      source: prompt ? "texte_libre" : "formulaire",
      prompt: prompt ?? "",
    }),
  list: (user: string) => call<PortalRequest[]>("GET", "/api/requests", user),
  approve: (user: string, id: string, token: string) =>
    call<PortalRequest>("POST", `/api/requests/${id}/approve`, user, { token }),
  reject: (user: string, id: string) => call<PortalRequest>("POST", `/api/requests/${id}/reject`, user),
  rollback: (user: string, id: string) => call<Planned>("POST", `/api/requests/${id}/rollback`, user),
  audit: (user: string) => call<AuditEntry[]>("GET", "/api/audit?limit=200", user),
};

export const statusLabels: Record<Status, string> = {
  refusee: "Refusée",
  echec: "Échec technique",
  bloquee: "Bloquée",
  sans_changement: "Sans changement",
  dry_run: "Dry-run",
  attente_approbation: "En attente d'approbation",
  rejetee: "Rejetée",
  appliquee: "Livrée",
  echec_application: "Échec de livraison",
};
