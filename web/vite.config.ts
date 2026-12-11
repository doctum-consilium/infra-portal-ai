import react from "@vitejs/plugin-react";
import { defineConfig } from "vitest/config";

// L'interface appelle l'API par des chemins relatifs (/api/…). En
// développement et en aperçu, Vite les relaie vers le backend Go.
const api = process.env.PORTAL_API ?? "http://localhost:18082";
const proxy = { "/api": api, "/healthz": api, "/readyz": api, "/version": api, "/metrics": api };

export default defineConfig({
  plugins: [react()],
  server: { port: 5183, strictPort: true, proxy },
  preview: { port: 5183, strictPort: true, proxy },
  test: {
    environment: "jsdom",
    setupFiles: ["./src/setupTests.ts"],
    css: false,
  },
});
