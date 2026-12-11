import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it, vi } from "vitest";
import type { PortalRequest } from "../api";
import { request } from "../fixtures";
import { Review } from "./Review";

function show(r: PortalRequest, options: { token?: string; dryRun?: boolean } = {}) {
  const handlers = { onApprove: vi.fn(), onReject: vi.fn(), onRollback: vi.fn(), onReplan: vi.fn() };
  render(<Review request={r} token={options.token} dryRun={options.dryRun ?? false} {...handlers} />);
  return handlers;
}

const approveButton = () => screen.getByRole("button", { name: "Approuver et livrer" });

describe("Review", () => {
  it("montre le code assemblé, le diff et les étapes", () => {
    show(request(), { token: "jeton" });
    expect(screen.getByText(/module "this"/)).toBeInTheDocument();
    expect(screen.getByLabelText("Diff")).toHaveTextContent("Plan: 4 to add");
    expect(screen.getByText(/terraform plan/)).toBeInTheDocument();
    expect(screen.getByText("Aucun constat.")).toBeInTheDocument();
  });

  it("approuve avec le jeton du plan quand rien ne bloque", async () => {
    const handlers = show(request(), { token: "jeton-du-plan" });
    expect(approveButton()).toBeEnabled();
    await userEvent.setup().click(approveButton());
    expect(handlers.onApprove).toHaveBeenCalledWith("jeton-du-plan");
  });

  it("désactive l'approbation quand un constat est bloquant", async () => {
    const blocked = request({
      status: "bloquee",
      blocking: true,
      findings: [
        { source: "conftest", rule: "no-latest-image", severity: "bloquant", message: "L'image n'a pas de version précise." },
        { source: "conftest", rule: "single-replica", severity: "avertissement", message: "Un seul réplica." },
      ],
    });
    const handlers = show(blocked, { token: "jeton" });
    expect(approveButton()).toBeDisabled();
    await userEvent.setup().click(approveButton());
    expect(handlers.onApprove).not.toHaveBeenCalled();
    expect(screen.getByRole("status")).toHaveTextContent("1 constat(s) bloquant(s)");
    expect(screen.getByText("no-latest-image")).toBeInTheDocument();
    expect(screen.getByText("L'image n'a pas de version précise.")).toBeInTheDocument();
  });

  it("désactive l'approbation en mode dry-run", () => {
    show(request({ status: "dry_run" }), { dryRun: true });
    expect(approveButton()).toBeDisabled();
    expect(screen.getByRole("status")).toHaveTextContent("dry-run");
  });

  it("désactive l'approbation sans jeton et propose de replanifier", async () => {
    const handlers = show(request());
    expect(approveButton()).toBeDisabled();
    await userEvent.setup().click(screen.getByRole("button", { name: "Replanifier" }));
    expect(handlers.onReplan).toHaveBeenCalled();
  });

  it("exige une case cochée avant une livraison qui supprime", async () => {
    const user = userEvent.setup();
    const destructive = request({ destructive: true, rollback_of: "20261210-110000-aaaaaa", summary: { add: 0, change: 0, destroy: 2 } });
    const handlers = show(destructive, { token: "jeton" });
    expect(approveButton()).toBeDisabled();
    await user.click(screen.getByLabelText(/Je confirme la suppression de 2 objet/));
    expect(approveButton()).toBeEnabled();
    await user.click(approveButton());
    expect(handlers.onApprove).toHaveBeenCalledWith("jeton");
  });

  it("ne propose le retour arrière que pour une demande livrée et non annulée", async () => {
    const handlers = show(request({ status: "appliquee", commit: "0123456789abcdef", sync: "synchronisé" }));
    expect(screen.queryByRole("button", { name: "Approuver et livrer" })).toBeNull();
    await userEvent.setup().click(screen.getByRole("button", { name: "Préparer le retour arrière" }));
    expect(handlers.onRollback).toHaveBeenCalled();
  });

  it("ne propose plus le retour arrière d'une demande déjà annulée", () => {
    show(request({ status: "appliquee", rolled_back_by: "20261210-130000-bbbbbb" }));
    expect(screen.queryByRole("button", { name: "Préparer le retour arrière" })).toBeNull();
    expect(screen.getByText(/Annulée par la demande/)).toBeInTheDocument();
  });

  it("affiche les refus d'une demande hors schéma, sans bouton d'approbation", () => {
    show(request({ status: "refusee", errors: ["cpu_limit : hors bornes (1 à 16)"], steps: [], code: {}, diff: "" }));
    expect(screen.getByLabelText("Refus")).toHaveTextContent("hors bornes");
    expect(screen.queryByRole("button", { name: "Approuver et livrer" })).toBeNull();
  });
});
