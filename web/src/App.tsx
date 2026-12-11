import { useCallback, useEffect, useState } from "react";
import { api } from "./api";
import type { AuditEntry, Info, Interpretation, Module, Params, PortalRequest } from "./api";
import { AuditLog } from "./components/AuditLog";
import { FreeText } from "./components/FreeText";
import { History } from "./components/History";
import { ModuleForm } from "./components/ModuleForm";
import { Review } from "./components/Review";

type Tab = "demande" | "historique" | "audit";

interface Current {
  request: PortalRequest;
  token?: string;
}

export function App() {
  const [user, setUser] = useState("lea");
  const [tab, setTab] = useState<Tab>("demande");
  const [info, setInfo] = useState<Info | null>(null);
  const [modules, setModules] = useState<Module[]>([]);
  const [selected, setSelected] = useState<string | null>(null);
  const [proposal, setProposal] = useState<(Interpretation & { prompt: string }) | null>(null);
  const [current, setCurrent] = useState<Current | null>(null);
  const [history, setHistory] = useState<PortalRequest[]>([]);
  const [audit, setAudit] = useState<AuditEntry[]>([]);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");

  // run enveloppe un appel : indicateur d'attente et message d'erreur lisible.
  const run = useCallback(async (action: () => Promise<void>) => {
    setBusy(true);
    setError("");
    try {
      await action();
    } catch (e) {
      setError(e instanceof Error ? e.message : "Erreur inattendue");
    } finally {
      setBusy(false);
    }
  }, []);

  useEffect(() => {
    let alive = true;
    Promise.all([api.info(""), api.catalog("")])
      .then(([i, c]) => {
        if (!alive) return;
        setInfo(i);
        setModules(c);
        // Derrière le proxy d'authentification, l'identité n'est pas saisie :
        // c'est celle que le proxy a transmise.
        if (i.require_user) {
          void api.me().then((me) => {
            if (alive) setUser(me.user);
          });
        }
      })
      .catch((e: unknown) => {
        if (alive) setError(e instanceof Error ? e.message : "Erreur inattendue");
      });
    return () => {
      alive = false;
    };
  }, []);

  const openTab = (next: Tab) => {
    setTab(next);
    if (next === "historique") void run(async () => setHistory(await api.list(user)));
    if (next === "audit") void run(async () => setAudit(await api.audit(user)));
  };

  const interpret = (text: string) =>
    run(async () => {
      const result = await api.interpret(user, text);
      setProposal({ ...result, prompt: text });
      setSelected(result.module);
      setCurrent(null);
    });

  const submit = (moduleName: string, params: Params, prompt?: string) =>
    run(async () => {
      const planned = await api.submit(user, moduleName, params, prompt);
      setCurrent({ request: planned.request, token: planned.token });
    });

  const approve = (token: string) =>
    run(async () => {
      if (!current) return;
      try {
        setCurrent({ request: await api.approve(user, current.request.id, token) });
      } catch (e) {
        // Un jeton refusé est brûlé : on l'oublie, il faudra replanifier.
        setCurrent({ request: current.request });
        throw e;
      }
    });

  const reject = () =>
    run(async () => {
      if (current) setCurrent({ request: await api.reject(user, current.request.id) });
    });

  const rollback = () =>
    run(async () => {
      if (!current) return;
      const planned = await api.rollback(user, current.request.id);
      setCurrent({ request: planned.request, token: planned.token });
    });

  const replan = () => {
    if (current?.request.params) void submit(current.request.module, current.request.params, current.request.prompt);
  };

  const module = modules.find((m) => m.name === selected) ?? null;
  const formKey = `${selected}-${proposal ? JSON.stringify(proposal.params) : "vide"}`;

  return (
    <div className="app">
      <header className="top">
        <h1>Portail d'infrastructure</h1>
        <div className="badges">
          {info?.dry_run && <span className="badge warn">dry-run : rien n'est livré</span>}
          {info && <span className="badge">IA : {info.llm_mode === "mock" ? "faux modèle" : "modèle réel"}</span>}
          {info && <span className="badge">{info.gitops ? (info.argocd ? "GitOps + ArgoCD" : "GitOps sans sync") : "sans GitOps"}</span>}
          <label className="user">
            Utilisateur
            {info?.require_user ? (
              <output aria-label="Utilisateur">{user}</output>
            ) : (
              <input value={user} onChange={(e) => setUser(e.target.value)} aria-label="Utilisateur" maxLength={254} />
            )}
          </label>
        </div>
      </header>

      <nav className="tabs" aria-label="Sections">
        {(["demande", "historique", "audit"] as Tab[]).map((t) => (
          <button key={t} className={tab === t ? "active" : ""} onClick={() => openTab(t)}>
            {t === "demande" ? "Nouvelle demande" : t === "historique" ? "Historique" : "Journal d'audit"}
          </button>
        ))}
      </nav>

      {error && (
        <p className="error" role="alert">
          {error}
        </p>
      )}

      {tab === "demande" && !current && (
        <main className="columns">
          <section>
            <h2>En texte libre</h2>
            <FreeText busy={busy} llmMode={info?.llm_mode ?? "mock"} onInterpret={interpret} />
            <h2>Ou choisissez un module du catalogue</h2>
            <ul className="catalog">
              {modules.map((m) => (
                <li key={m.name} className={[m.name === selected ? "selected" : "", m.available ? "" : "unavailable"].join(" ").trim()}>
                  <button
                    className="card"
                    onClick={() => {
                      setSelected(m.name);
                      setProposal(null);
                    }}
                  >
                    <strong>{m.title}</strong>
                    <span className="badge small">{m.kind === "terraform" ? "Terraform" : "GitOps"}</span>
                    {!m.available && <span className="badge small warn">indisponible</span>}
                    <span className="desc">{m.description}</span>
                    {!m.available && m.reason && <span className="reason">{m.reason}</span>}
                  </button>
                </li>
              ))}
            </ul>
          </section>
          <section>
            {module ? (
              <>
                <h2>{module.title}</h2>
                {proposal && proposal.module === module.name && (
                  <div className="proposal" role="status">
                    <strong>Proposition de l'IA.</strong> Relisez les champs avant de planifier.
                    {proposal.errors && (
                      <ul>
                        {proposal.errors.map((e) => (
                          <li key={e}>{e}</li>
                        ))}
                      </ul>
                    )}
                  </div>
                )}
                <ModuleForm
                  key={formKey}
                  module={module}
                  initial={proposal?.module === module.name ? proposal.params : undefined}
                  busy={busy}
                  onSubmit={(params) => submit(module.name, params, proposal?.module === module.name ? proposal.prompt : undefined)}
                />
              </>
            ) : (
              <p className="meta">Décrivez un besoin ou choisissez un module pour afficher son formulaire.</p>
            )}
          </section>
        </main>
      )}

      {current && tab !== "audit" && (
        <main>
          <button className="link" onClick={() => setCurrent(null)}>
            ← Retour
          </button>
          <Review
            request={current.request}
            token={current.token}
            dryRun={info?.dry_run ?? false}
            busy={busy}
            onApprove={approve}
            onReject={reject}
            onRollback={rollback}
            onReplan={replan}
          />
        </main>
      )}

      {tab === "historique" && !current && (
        <main>
          <History requests={history} onOpen={(request) => setCurrent({ request })} />
        </main>
      )}

      {tab === "audit" && (
        <main>
          <AuditLog entries={audit} />
        </main>
      )}
    </div>
  );
}
