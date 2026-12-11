import { useState } from "react";
import type { FormEvent } from "react";
import type { Module, Param, Params, ParamValue } from "../api";

interface Props {
  module: Module;
  // Valeurs proposées (par l'IA ou par une demande précédente).
  initial?: Params;
  busy?: boolean;
  onSubmit: (params: Params) => void;
}

function startValue(param: Param, initial?: Params): ParamValue | "" {
  if (initial && initial[param.name] !== undefined) return initial[param.name];
  if (param.default !== undefined) return param.default;
  return param.type === "bool" ? false : "";
}

// Le formulaire est construit depuis le schéma du module : un champ par
// paramètre, avec ses bornes. Aucun champ libre n'existe pour du code.
export function ModuleForm({ module, initial, busy, onSubmit }: Props) {
  const [values, setValues] = useState<Record<string, ParamValue | "">>(() =>
    Object.fromEntries(module.params.map((p) => [p.name, startValue(p, initial)])),
  );

  const set = (name: string, value: ParamValue | "") => setValues((v) => ({ ...v, [name]: value }));

  const submit = (event: FormEvent) => {
    event.preventDefault();
    const params: Params = {};
    for (const p of module.params) {
      const value = values[p.name];
      if (value === "") continue; // champ facultatif laissé vide : le défaut du serveur s'applique
      params[p.name] = p.type === "integer" ? Number(value) : value;
    }
    onSubmit(params);
  };

  return (
    <form className="module-form" onSubmit={submit} aria-label={`Formulaire ${module.title}`}>
      {module.params.map((p) => (
        <div className="field" key={p.name}>
          <label htmlFor={`param-${p.name}`}>
            {p.title || p.name}
            {p.required && <span className="required"> *</span>}
          </label>
          <Field param={p} value={values[p.name]} onChange={(v) => set(p.name, v)} />
          {p.description && <p className="hint">{p.description}</p>}
          {p.type === "integer" && (
            <p className="hint">
              Entre {p.min} et {p.max}.
            </p>
          )}
        </div>
      ))}
      <button type="submit" className="primary" disabled={busy || !module.available}>
        {busy ? "Planification en cours…" : "Planifier la demande"}
      </button>
      {!module.available && <p className="error">{module.unavailable_reason}</p>}
    </form>
  );
}

function Field({ param, value, onChange }: { param: Param; value: ParamValue | ""; onChange: (v: ParamValue | "") => void }) {
  const id = `param-${param.name}`;
  if (param.type === "bool") {
    return <input id={id} type="checkbox" checked={value === true} onChange={(e) => onChange(e.target.checked)} />;
  }
  if (param.enum && param.enum.length > 0) {
    return (
      <select id={id} value={String(value)} required={param.required} onChange={(e) => onChange(e.target.value)}>
        {param.required && <option value="">— choisir —</option>}
        {param.enum.map((option) => (
          <option key={option} value={option}>
            {option}
          </option>
        ))}
      </select>
    );
  }
  if (param.type === "integer") {
    return (
      <input
        id={id}
        type="number"
        step={1}
        min={param.min}
        max={param.max}
        required={param.required}
        value={value === "" ? "" : Number(value)}
        onChange={(e) => onChange(e.target.value === "" ? "" : Number(e.target.value))}
      />
    );
  }
  return (
    <input
      id={id}
      type="text"
      required={param.required}
      pattern={param.pattern}
      maxLength={253}
      value={String(value)}
      onChange={(e) => onChange(e.target.value)}
    />
  );
}
