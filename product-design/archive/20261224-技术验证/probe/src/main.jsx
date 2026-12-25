import "./app.css"; import { createRoot } from "react-dom/client"; import { lazy, Suspense } from "react";
const pages={router:lazy(()=>import("./router.jsx")),pdf4:lazy(()=>import("./pdf4.jsx")),pdf57:lazy(()=>import("./pdf57.jsx")),pdf6poly:lazy(()=>import("./pdf6poly.jsx")), graph:lazy(()=>import("./graph.jsx")), table:lazy(()=>import("./table.jsx")), pdf:lazy(()=>import("./pdf.jsx")) , pdflegacy:lazy(()=>import("./pdflegacy.jsx"))};
const P=pages[new URLSearchParams(location.search).get("p")];
createRoot(document.getElementById("root")).render(<Suspense fallback="…"><P/></Suspense>);
