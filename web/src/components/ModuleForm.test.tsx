import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it, vi } from "vitest";
import { namespaceModule, webModule } from "../fixtures";
import { ModuleForm } from "./ModuleForm";

describe("ModuleForm", () => {
  it("construit un champ par paramètre du schéma, avec ses bornes", () => {
    render(<ModuleForm module={namespaceModule} onSubmit={() => {}} />);

    const team = screen.getByLabelText(/Équipe/) as HTMLInputElement;
    expect(team.type).toBe("text");
    expect(team.required).toBe(true);
    expect(team.pattern).toBe("[a-z][a-z0-9-]{1,20}");

    const cpu = screen.getByLabelText(/Quota CPU/) as HTMLInputElement;
    expect(cpu.type).toBe("number");
    expect(cpu.min).toBe("1");
    expect(cpu.max).toBe("16");
    expect(cpu.value).toBe("2");

    const environment = screen.getByLabelText(/Environnement/) as HTMLSelectElement;
    expect(Array.from(environment.options).map((o) => o.value)).toEqual(["dev", "staging", "prod"]);

    expect((screen.getByLabelText(/Astreinte/) as HTMLInputElement).type).toBe("checkbox");
    // Aucun champ libre pour du code : seulement les 4 paramètres déclarés.
    expect(screen.queryByRole("textbox", { name: /hcl|yaml|code/i })).toBeNull();
    expect(screen.getAllByRole("textbox")).toHaveLength(1);
  });

  it("envoie des valeurs typées : nombres en nombres, booléens en booléens", async () => {
    const onSubmit = vi.fn();
    const user = userEvent.setup();
    render(<ModuleForm module={namespaceModule} onSubmit={onSubmit} />);

    await user.type(screen.getByLabelText(/Équipe/), "paiement");
    await user.clear(screen.getByLabelText(/Quota CPU/));
    await user.type(screen.getByLabelText(/Quota CPU/), "4");
    await user.selectOptions(screen.getByLabelText(/Environnement/), "prod");
    await user.click(screen.getByLabelText(/Astreinte/));
    await user.click(screen.getByRole("button", { name: "Planifier la demande" }));

    expect(onSubmit).toHaveBeenCalledWith({ team: "paiement", environment: "prod", cpu_limit: 4, on_call: true });
  });

  it("préremplit le formulaire avec la proposition de l'IA", () => {
    render(<ModuleForm module={namespaceModule} initial={{ team: "paiement", cpu_limit: 8 }} onSubmit={() => {}} />);
    expect((screen.getByLabelText(/Équipe/) as HTMLInputElement).value).toBe("paiement");
    expect((screen.getByLabelText(/Quota CPU/) as HTMLInputElement).value).toBe("8");
  });

  it("n'envoie rien tant qu'un champ obligatoire est vide", async () => {
    const onSubmit = vi.fn();
    render(<ModuleForm module={namespaceModule} onSubmit={onSubmit} />);
    await userEvent.setup().click(screen.getByRole("button", { name: "Planifier la demande" }));
    expect(onSubmit).not.toHaveBeenCalled();
  });

  it("désactive l'envoi d'un module indisponible et dit pourquoi", () => {
    render(<ModuleForm module={webModule} onSubmit={() => {}} />);
    expect(screen.getByRole("button", { name: "Planifier la demande" })).toBeDisabled();
    expect(screen.getByText(/aucun dépôt n'est configuré sur ce portail \(GITOPS_REPO_URL\)/)).toBeInTheDocument();
  });
});
