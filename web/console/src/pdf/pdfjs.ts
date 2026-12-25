import "./missingBuiltins";
import { GlobalWorkerOptions } from "pdfjs-dist/legacy/build/pdf.min.mjs";
import workerUrl from "./worker?worker&url";

// The worker is part of the build: nothing comes from a CDN, so that PDFs open without internet access.
GlobalWorkerOptions.workerSrc = workerUrl;

export { getDocument, type PDFDocumentProxy } from "pdfjs-dist/legacy/build/pdf.min.mjs";
