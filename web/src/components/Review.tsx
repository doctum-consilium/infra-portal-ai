import { useState } from "react";
import type { PortalRequest } from "../api";
import { statusLabels } from "../api";

interface Props {
  request: PortalRequest;
  // Jeton reçu à la planification. Absent si la demande vient de l'historique.
  token?: string;
  dryRun: boolean;
  busy?: boolean;
  onApprove: (token: string) => void;
  onReject: () => void;
  onRollback: () => void;
  onReplan: () => void;
}

function diffClass(line: string): string {
  if (line.startsWith("+") || line.trimStart().startsWith("+ ")) return "add";
  if (line.startsWith("-") || line.trimStart().startsWith("- ")) return "del";
  if (line.trimStart().startsWith("~ ")) return "chg";
  return "";
}

// Écran de revue : ce qui a été assemblé, ce qui va changer, ce que les
// analyseurs en disent. L'approbation n'est possible que sans constat
// bloquant et avec le jeton du plan affiché.
export function Review({ request, token, dryRun, busy, onApprove, onReject, onRollback, onReplan }: Props) {
  const [destroyAccepted, setDestroyAccepted] = useState(false);
  const awaiting = request.status === "attente_approbation";
  const blockingCount = request.findings.filter((f) => f.severity === "bloquant").length;
  const canApprove = awaiting && !request.blocking && !dryRun && Boolean(token) && (!request.destructive || destroyAccepted);

  let reason = "";
  if (request.blocking) reason = `${blockingCount} constat(s) bloquant(s) : l'approbation est interdite.`;
  else if (dryRun) reason = "Mode dry-run : le portail planifie et analyse, il ne livre rien.";
  else if (awaiting && !token)
    reason = "Le jeton de confirmation n'est rendu qu'une fois, à la planification. Replanifiez pour approuver.";
  else if (awaiting && request.destructive && !destroyAccepted) reason = "Cette livraison supprime des objets : cochez la case pour confirmer.";

  return (
    <section className="review" aria-label="Revue de la demande">
      <header className="review-head">
        <h2>
          {request.module} <small>{request.stack_key}</small>
        </h2>
        <span className={`badge status-${request.status}`}>{statusLabels[request.status]}</span>
      </header>
      <p className="meta">
        Demande <code>{request.id}</code> par <strong>{request.requester}</strong>
        {request.rollback_of && (
          <>
            {" "}
            · retour arrière de <code>{request.rollback_of}</code>
          </>
        )}
        {request.fingerprint && (
          <>
            {" "}
            · empreinte <code title={request.fingerprint}>{request.fingerprint.slice(0, 16)}</code>
          </>
        )}
      </p>
      {request.prompt && <p className="meta">Texte d'origine : « {request.prompt} »</p>}

      {request.errors && request.errors.length > 0 && (
        <ul className="errors" aria-label="Refus">
          {request.errors.map((e) => (
            <li key={e}>{e}</li>
          ))}
        </ul>
      )}

      {request.steps && request.steps.length > 0 && (
        <>
          <h3>Étapes</h3>
          <ol className="steps">
            {request.steps.map((s) => (
              <li key={s.name} className={s.ok ? "ok" : "ko"}>
                <span>{s.ok ? "✓" : "✗"}</span> {s.name} <small>{s.duration_ms} ms</small>
                {s.output && <pre>{s.output}</pre>}
              </li>
            ))}
          </ol>
        </>
      )}

      {request.code && Object.keys(request.code).length > 0 && (
        <>
          <h3>Code assemblé</h3>
          {Object.entries(request.code).map(([name, content]) => (
            <details key={name} open={Object.keys(request.code ?? {}).length === 1}>
              <summary>{name}</summary>
              <pre>{content}</pre>
            </details>
          ))}
        </>
      )}

      {request.diff && (
        <>
          <h3>
            Changements{" "}
            <small>
              +{request.summary.add} ~{request.summary.change} −{request.summary.destroy}
            </small>
          </h3>
          <pre className="diff" aria-label="Diff">
            {request.diff.split("\n").map((line, i) => (
              <span key={i} className={diffClass(line)}>
                {line + "\n"}
              </span>
            ))}
          </pre>
        </>
      )}

      <h3>Constats</h3>
      {request.findings.length === 0 ? (
        <p className="meta">Aucun constat.</p>
      ) : (
        <table className="findings">
          <thead>
            <tr>
              <th>Sévérité</th>
              <th>Source</th>
              <th>Règle</th>
              <th>Message</th>
            </tr>
          </thead>
          <tbody>
            {request.findings.map((f, i) => (
              <tr key={i} className={f.severity}>
                <td>{f.severity}</td>
                <td>{f.source}</td>
                <td>
                  <code>{f.rule}</code>
                </td>
                <td>{f.message}</td>
              </tr>
            ))}
          </tbody>
        </table>
      )}

      {(request.commit || request.sync || request.apply_output) && (
        <>
          <h3>Livraison</h3>
          {request.decision && (
            <p className="meta">
              {request.decision.action === "approuvee" ? "Approuvée" : "Rejetée"} par <strong>{request.decision.by}</strong>
            </p>
          )}
          {request.commit && (
            <p className="meta">
              Commit GitOps <code>{request.commit.slice(0, 12)}</code> · {request.sync}
            </p>
          )}
          {request.apply_output && <pre>{request.apply_output}</pre>}
        </>
      )}

      <footer className="actions">
        {awaiting && request.destructive && !request.blocking && (
          <label className="confirm-destroy">
            <input type="checkbox" checked={destroyAccepted} onChange={(e) => setDestroyAccepted(e.target.checked)} />
            Je confirme la suppression de {request.summary.destroy} objet(s).
          </label>
        )}
        {reason && (
          <p className="reason" role="status">
            {reason}
          </p>
        )}
        <div className="row">
          {(awaiting || request.status === "bloquee" || request.status === "dry_run") && (
            <button className="primary" disabled={!canApprove || busy} onClick={() => token && onApprove(token)}>
              {busy ? "Livraison en cours…" : "Approuver et livrer"}
            </button>
          )}
          {awaiting && (
            <button disabled={busy} onClick={onReject}>
              Rejeter
            </button>
          )}
          {awaiting && !token && (
            <button disabled={busy} onClick={onReplan}>
              Replanifier
            </button>
          )}
          {request.status === "appliquee" && !request.rolled_back_by && (
            <button disabled={busy} onClick={onRollback}>
              Préparer le retour arrière
            </button>
          )}
        </div>
        {request.rolled_back_by && (
          <p className="meta">
            Annulée par la demande <code>{request.rolled_back_by}</code>.
          </p>
        )}
      </footer>
    </section>
  );
}
