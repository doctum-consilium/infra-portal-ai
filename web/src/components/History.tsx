import type { PortalRequest } from "../api";
import { statusLabels } from "../api";

interface Props {
  requests: PortalRequest[];
  onOpen: (request: PortalRequest) => void;
}

// Historique : qui a demandé quoi, quelle décision, quel commit.
export function History({ requests, onOpen }: Props) {
  if (requests.length === 0) return <p className="meta">Aucune demande pour l'instant.</p>;
  return (
    <table className="history">
      <thead>
        <tr>
          <th>Date</th>
          <th>Demandeur</th>
          <th>Module</th>
          <th>Objet</th>
          <th>État</th>
          <th>Décision</th>
          <th>Commit</th>
          <th></th>
        </tr>
      </thead>
      <tbody>
        {requests.map((r) => (
          <tr key={r.id}>
            <td>{new Date(r.created_at).toLocaleString("fr-FR")}</td>
            <td>{r.requester}</td>
            <td>
              {r.module}
              {r.rollback_of && <span className="badge small">retour arrière</span>}
            </td>
            <td>{r.stack_key ?? "—"}</td>
            <td>
              <span className={`badge status-${r.status}`}>{statusLabels[r.status]}</span>
              {r.rolled_back_by && <span className="badge small">annulée</span>}
            </td>
            <td>{r.decision ? `${r.decision.action === "approuvee" ? "approuvée" : "rejetée"} par ${r.decision.by}` : "—"}</td>
            <td>{r.commit ? <code>{r.commit.slice(0, 8)}</code> : "—"}</td>
            <td>
              <button onClick={() => onOpen(r)} aria-label={`Ouvrir la demande ${r.id}`}>
                Ouvrir
              </button>
            </td>
          </tr>
        ))}
      </tbody>
    </table>
  );
}
