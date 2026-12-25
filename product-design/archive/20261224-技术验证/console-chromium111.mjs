import { chromium } from "playwright"; import { createServer } from "node:http"; import { readFile } from "node:fs/promises"; import { extname, join } from "node:path";
const [,,exe,...dirs]=process.argv; const mime={".js":"text/javascript",".mjs":"text/javascript",".css":"text/css",".html":"text/html"};
const b=await chromium.launch({executablePath:exe});
for(const dir of dirs){const s=createServer(async(q,p)=>{let f=new URL(q.url,"http://x").pathname;if(f==="/")f="/index.html";try{const d=await readFile(join(dir,f));p.writeHead(200,{"content-type":mime[extname(f)]||"application/octet-stream"});p.end(d);}catch{p.writeHead(404);p.end("{}");}});await new Promise(r=>s.listen(0,"127.0.0.1",r));
 const pg=await b.newPage({viewport:{width:1440,height:900}});const e=[];pg.on("pageerror",x=>e.push(x.message));await pg.goto(`http://127.0.0.1:${s.address().port}/`);await pg.waitForTimeout(2500);const t=(await pg.evaluate(()=>document.body.innerText)).slice(0,200).replace(/\n+/g," | ");console.log(dir.split("/").slice(-2).join("/"),"errors",e.slice(0,2),"text:",t);await pg.screenshot({path:dir+"/../shot111.png"});await pg.close();s.close();s.closeAllConnections?.();}
await b.close();
