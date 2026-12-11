import { useState } from "react";
import type { FormEvent } from "react";

interface Props {
  busy?: boolean;
  llmMode: string;
  onInterpret: (text: string) => void;
}

const examples = [
  "Crée un namespace pour l'équipe paiement avec 4 CPU et 8 Go",
  "Déploie l'application vitrine de l'équipe paiement, image nginxinc/nginx-unprivileged:1.29-alpine, 2 réplicas",
  "Ajoute une fiche pour le service api de l'équipe paiement, critique, avec astreinte, contact lea@example.com",
];

// Le texte libre ne part jamais vers l'infrastructure. L'IA le traduit en
// une proposition {module, paramètres}, que l'utilisateur relit dans le formulaire.
export function FreeText({ busy, llmMode, onInterpret }: Props) {
  const [text, setText] = useState("");
  const submit = (event: FormEvent) => {
    event.preventDefault();
    if (text.trim()) onInterpret(text.trim());
  };
  return (
    <form className="free-text" onSubmit={submit}>
      <label htmlFor="free-text">Décrivez votre besoin</label>
      <textarea
        id="free-text"
        rows={3}
        maxLength={2000}
        value={text}
        placeholder={examples[0]}
        onChange={(e) => setText(e.target.value)}
      />
      <div className="row">
        <button type="submit" disabled={busy || !text.trim()}>
          {busy ? "Traduction…" : "Proposer un module"}
        </button>
        <span className="hint">
          L'IA ({llmMode === "mock" ? "faux modèle déterministe" : "modèle réel"}) choisit un module et remplit le formulaire. Elle
          n'écrit aucun code.
        </span>
      </div>
      <ul className="examples">
        {examples.map((example) => (
          <li key={example}>
            <button type="button" className="link" onClick={() => setText(example)}>
              {example}
            </button>
          </li>
        ))}
      </ul>
    </form>
  );
}
