import "@xyflow/react/dist/style.css";
import "leaflet/dist/leaflet.css";
import { StrictMode } from "react";
import { createRoot } from "react-dom/client";
import { App } from "./App";
import { ThemeProvider, ToastProvider } from "./design-system";
import "./i18n";
import "./styles.css";
import "./tokens/environment-rail.css";

// In a browser that is too old, public/browser-support.js has put a notice in its place.
const root = document.getElementById("root");
if (root) {
  createRoot(root).render(
    <StrictMode>
      <ThemeProvider>
        <ToastProvider>
          <App />
        </ToastProvider>
      </ThemeProvider>
    </StrictMode>,
  );
}
