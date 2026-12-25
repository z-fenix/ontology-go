import "./poly.js";
import * as P from "pdfjs-dist/legacy/build/pdf.min.mjs"; import W from "./polyworker.js?worker"; import { useEffect } from "react";
P.GlobalWorkerOptions.workerPort=new W();
const src=`%PDF-1.4
1 0 obj<</Type/Catalog/Pages 2 0 R>>endobj
2 0 obj<</Type/Pages/Kids[3 0 R]/Count 1>>endobj
3 0 obj<</Type/Page/Parent 2 0 R/MediaBox[0 0 300 200]/Contents 4 0 R/Resources<</Font<</F1<</Type/Font/Subtype/Type1/BaseFont/Helvetica>>>>>>>>endobj
4 0 obj<</Length 44>>stream
BT /F1 24 Tf 40 100 Td (Hello PDF 111) Tj ET
endstream endobj
trailer<</Root 1 0 R>>`;
export default function X(){ useEffect(()=>{(async()=>{try{const d=await P.getDocument({data:new TextEncoder().encode(src)}).promise;const g=await d.getPage(1);const v=g.getViewport({scale:1});const c=document.getElementById("c");c.width=300;c.height=200;await g.render({canvas:c,canvasContext:c.getContext("2d"),viewport:v}).promise;const t=await g.getTextContent();window.__r="ok:"+t.items.map(i=>i.str).join("");}catch(e){window.__r="ERR "+e.name+": "+e.message;}})();},[]); return <canvas id="c"/>; }
