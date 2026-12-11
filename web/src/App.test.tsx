import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { App } from "./App";
import type { Info } from "./api";
import { namespaceModule, request, webModule } from "./fixtures";

const info: Info = { dry_run: false, llm_mode: "mock", gitops: false, argocd: false, cluster: true, allow_destroy: false, token_ttl_seconds: 900 };

interface Call {
  method: string;
  path: string;
  body?: unknown;
  user?: string;
}

// fakeBackend remplace fetch : il note chaque appel et rend la réponse prévue pour « MÉTHODE chemin ».
function fakeBackend(routes: Record<string, { status?: number; body: unknown }>) {
  const calls: Call[] = [];
  vi.stubGlobal(
    "fetch",
    vi.fn(async (path: string, init?: RequestInit) => {
      const method = init?.method ?? "GET";
      const headers = (init?.headers ?? {}) as Record<string, string>;
      calls.push({ method, path, body: init?.body ? JSON.parse(String(init.body)) : undefined, user: headers["X-Forwarded-User"] });
      const route = routes[`${method} ${path}`];
      if (!route) return new Response(JSON.stringify({ error: "route inconnue" }), { status: 404 });
      return new Response(JSON.stringify(route.body), { status: route.status ?? 200 });
    }),
  );
  return calls;
}

const base = {
  "GET /api/info": { body: info },
  "GET /api/catalog": { body: [namespaceModule, webModule] },
};

describe("App", () => {
  beforeEach(() => vi.restoreAllMocks());
  afterEach(() => vi.unstubAllGlobals());

  it("va du texte libre à la livraison : proposition, formulaire, revue, approbation", async () => {
    const planned = request();
    const calls = fakeBackend({
      ...base,
      "POST /api/interpret": { body: { module: "team-namespace", params: { team: "paiement", cpu_limit: 4 }, valid: true } },
      "POST /api/requests": { status: 201, body: { request: planned, token: "jeton-du-plan" } },
      [`POST /api/requests/${planned.id}/approve`]: { body: { ...planned, status: "appliquee", apply_output: "Apply complete!" } },
    });
    const user = userEvent.setup();
    render(<App />);

    await screen.findByText("Namespace d'équipe");
    await user.type(screen.getByLabelText("Décrivez votre besoin"), "Un namespace pour l'équipe paiement avec 4 CPU");
    await user.click(screen.getByRole("button", { name: "Proposer un module" }));

    // La proposition de l'IA arrive dans le formulaire : l'humain la relit.
    expect(await screen.findByText(/Proposition de l'IA/)).toBeInTheDocument();
    expect((screen.getByLabelText(/Équipe/) as HTMLInputElement).value).toBe("paiement");
    expect((screen.getByLabelText(/Quota CPU/) as HTMLInputElement).value).toBe("4");
    expect(calls.filter((c) => c.path === "/api/requests")).toHaveLength(0);

    await user.click(screen.getByRole("button", { name: "Planifier la demande" }));
    await screen.findByLabelText("Revue de la demande");
    const submit = calls.find((c) => c.method === "POST" && c.path === "/api/requests");
    expect(submit?.body).toEqual({
      module: "team-namespace",
      params: { team: "paiement", environment: "dev", cpu_limit: 4, on_call: false },
      source: "texte_libre",
      prompt: "Un namespace pour l'équipe paiement avec 4 CPU",
    });
    expect(submit?.user).toBe("lea");

    await user.click(screen.getByRole("button", { name: "Approuver et livrer" }));
    expect(await screen.findByText("Livrée")).toBeInTheDocument();
    const approve = calls.find((c) => c.path.endsWith("/approve"));
    expect(approve?.body).toEqual({ token: "jeton-du-plan" });
    expect(screen.getByText("Apply complete!")).toBeInTheDocument();
  });

  it("affiche le bandeau dry-run et bloque l'approbation", async () => {
    fakeBackend({
      "GET /api/info": { body: { ...info, dry_run: true } },
      "GET /api/catalog": { body: [namespaceModule] },
      "POST /api/requests": { status: 201, body: { request: request({ status: "dry_run" }) } },
    });
    const user = userEvent.setup();
    render(<App />);
    expect(await screen.findByText(/dry-run : rien n'est livré/)).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: /Namespace d'équipe/ }));
    await user.type(screen.getByLabelText(/Équipe/), "paiement");
    await user.click(screen.getByRole("button", { name: "Planifier la demande" }));
    expect(await screen.findByRole("button", { name: "Approuver et livrer" })).toBeDisabled();
  });

  it("montre le refus du serveur et oublie le jeton brûlé", async () => {
    const planned = request();
    fakeBackend({
      ...base,
      "POST /api/requests": { status: 201, body: { request: planned, token: "jeton" } },
      [`POST /api/requests/${planned.id}/approve`]: { status: 403, body: { error: "le code ou le plan a changé depuis l'émission du jeton : relancez la demande" } },
    });
    const user = userEvent.setup();
    render(<App />);
    await user.click(await screen.findByRole("button", { name: /Namespace d'équipe/ }));
    await user.type(screen.getByLabelText(/Équipe/), "paiement");
    await user.click(screen.getByRole("button", { name: "Planifier la demande" }));
    await user.click(await screen.findByRole("button", { name: "Approuver et livrer" }));

    expect(await screen.findByRole("alert")).toHaveTextContent("le code ou le plan a changé");
    await waitFor(() => expect(screen.getByRole("button", { name: "Approuver et livrer" })).toBeDisabled());
    expect(screen.getByRole("button", { name: "Replanifier" })).toBeInTheDocument();
  });

  it("ouvre une demande livrée depuis l'historique et prépare son retour arrière", async () => {
    const applied = request({ status: "appliquee", module: "web-app", commit: "0123456789abcdef", sync: "synchronisé" });
    const rollback = request({ id: "20261210-130000-bbbbbb", rollback_of: applied.id, destructive: true, summary: { add: 0, change: 0, destroy: 2 } });
    const calls = fakeBackend({
      ...base,
      "GET /api/requests": { body: [applied] },
      [`POST /api/requests/${applied.id}/rollback`]: { status: 201, body: { request: rollback, token: "jeton-retour" } },
    });
    const user = userEvent.setup();
    render(<App />);
    await user.click(await screen.findByRole("button", { name: "Historique" }));
    await user.click(await screen.findByRole("button", { name: `Ouvrir la demande ${applied.id}` }));
    await user.click(screen.getByRole("button", { name: "Préparer le retour arrière" }));

    // Le retour arrière est une nouvelle demande : rien n'est livré tant qu'il n'est pas approuvé.
    expect(await screen.findByText(/retour arrière de/)).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Approuver et livrer" })).toBeDisabled();
    expect(calls.some((c) => c.path.endsWith("/approve"))).toBe(false);
  });
});
