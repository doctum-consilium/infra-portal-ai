import { render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it, vi } from "vitest";
import { request } from "../fixtures";
import { History } from "./History";

describe("History", () => {
  it("liste qui a demandé quoi, la décision et le commit", async () => {
    const applied = request({
      id: "20261210-120000-aaaaaa",
      module: "web-app",
      stack_key: "paiement/vitrine",
      status: "appliquee",
      decision: { by: "marc", at: "2026-12-10T12:05:00Z", action: "approuvee" },
      commit: "0123456789abcdef0123",
    });
    const rollback = request({ id: "20261210-130000-bbbbbb", rollback_of: applied.id, status: "attente_approbation" });
    const onOpen = vi.fn();
    render(<History requests={[rollback, applied]} onOpen={onOpen} />);

    const rows = screen.getAllByRole("row");
    expect(rows).toHaveLength(3);
    expect(within(rows[1]).getByText("retour arrière")).toBeInTheDocument();
    expect(within(rows[2]).getByText("approuvée par marc")).toBeInTheDocument();
    expect(within(rows[2]).getByText("01234567")).toBeInTheDocument();
    expect(within(rows[2]).getByText("Livrée")).toBeInTheDocument();

    await userEvent.setup().click(screen.getByRole("button", { name: `Ouvrir la demande ${applied.id}` }));
    expect(onOpen).toHaveBeenCalledWith(applied);
  });

  it("dit quand l'historique est vide", () => {
    render(<History requests={[]} onOpen={() => {}} />);
    expect(screen.getByText("Aucune demande pour l'instant.")).toBeInTheDocument();
  });
});
