import type { Module, PortalRequest } from "./api";

export const namespaceModule: Module = {
  name: "team-namespace",
  title: "Namespace d'équipe",
  description: "Crée le namespace d'une équipe.",
  version: "1.0.0",
  kind: "terraform",
  available: true,
  params: [
    { name: "team", title: "Équipe", type: "string", required: true, pattern: "[a-z][a-z0-9-]{1,20}" },
    { name: "environment", title: "Environnement", type: "string", required: false, enum: ["dev", "staging", "prod"], default: "dev" },
    { name: "cpu_limit", title: "Quota CPU (cœurs)", type: "integer", required: false, min: 1, max: 16, default: 2 },
    { name: "on_call", title: "Astreinte", type: "bool", required: false, default: false },
  ],
};

export const webModule: Module = {
  name: "web-app",
  title: "Application web",
  description: "Deployment et Service.",
  version: "1.0.0",
  kind: "manifests",
  available: false,
  reason: "Ce module livre par GitOps : aucun dépôt n'est configuré sur ce portail (GITOPS_REPO_URL).",
  params: [{ name: "name", title: "Nom", type: "string", required: true, pattern: "[a-z]+" }],
};

export function request(overrides: Partial<PortalRequest> = {}): PortalRequest {
  return {
    id: "20261210-120000-abcdef",
    created_at: "2026-12-10T12:00:00Z",
    requester: "lea",
    source: "formulaire",
    module: "team-namespace",
    kind: "terraform",
    params: { team: "paiement", cpu_limit: 4 },
    stack_key: "paiement",
    status: "attente_approbation",
    steps: [{ name: "terraform plan", ok: true, duration_ms: 120 }],
    code: { "main.tf": 'module "this" {\n  team = "paiement"\n}\n' },
    diff: "  + resource \"kubernetes_namespace_v1\" \"this\"\nPlan: 4 to add, 0 to change, 0 to destroy.",
    summary: { add: 4, change: 0, destroy: 0 },
    findings: [],
    blocking: false,
    destructive: false,
    fingerprint: "0123456789abcdef0123456789abcdef",
    ...overrides,
  };
}
