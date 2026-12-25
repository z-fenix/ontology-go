import "./missingBuiltins";

// PDF.js takes the export when it cannot start a worker and loads this module into the page.
export { WorkerMessageHandler } from "pdfjs-dist/legacy/build/pdf.worker.min.mjs";
