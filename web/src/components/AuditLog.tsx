import type { AuditEntry } from "../api";

// Journal d'audit : les dernières actions, la plus récente en premier.
export function AuditLog({ entries }: { entries: AuditEntry[] }) {
  if (entries.length === 0) return <p className="meta">Journal vide.</p>;
  return (
    <table className="audit">
      <thead>
        <tr>
          <th>Heure</th>
          <th>Acteur</th>
          <th>Action</th>
          <th>Issue</th>
          <th>Demande</th>
          <th>Détail</th>
        </tr>
      </thead>
      <tbody>
        {[...entries].reverse().map((e) => (
          <tr key={e.id} className={`outcome-${e.outcome}`}>
            <td>{new Date(e.ts).toLocaleTimeString("fr-FR")}</td>
            <td>{e.actor}</td>
            <td>{e.action}</td>
            <td>{e.outcome}</td>
            <td>{e.request_id ? <code>{e.request_id}</code> : "—"}</td>
            <td>
              <code className="detail">{describe(e)}</code>
            </td>
          </tr>
        ))}
      </tbody>
    </table>
  );
}

function describe(e: AuditEntry): string {
  if (!e.detail) return "";
  if (e.action === "commande") {
    const args = Array.isArray(e.detail.args) ? (e.detail.args as string[]).join(" ") : "";
    return `${String(e.detail.bin)} ${args}`.slice(0, 160);
  }
  return JSON.stringify(e.detail).slice(0, 160);
}
