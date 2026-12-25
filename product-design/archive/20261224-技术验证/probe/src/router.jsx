import { createRouter, createRootRoute, createRoute, RouterProvider, useNavigate, useSearch, useBlocker } from "@tanstack/react-router"; import { QueryClient, QueryClientProvider, useQuery } from "@tanstack/react-query"; import { useState } from "react";
const legacy={approvals:"approvals",agent:"agent",ontology:"proposals",ops:"monitor",reports:"reports"};
const root=createRootRoute({validateSearch:(s)=>({...s,page:typeof s.page==="string"?s.page:"overview"}),component:Page});
function Page(){const s=useSearch({strict:false});const nav=useNavigate();const [dirty,setDirty]=useState(false);const b=useBlocker({shouldBlockFn:()=>dirty,withResolver:true});const q=useQuery({queryKey:["p",s.page],queryFn:async()=>legacy[s.page]||s.page});
return <div><p id="page">{q.data}</p><p id="var">{String(s.var_site??"")}</p><button id="next" onClick={()=>nav({to:"/",search:(o)=>({...o,page:"reports"})})}>next</button><button id="dirty" onClick={()=>setDirty(true)}>dirty</button>{b.status==="blocked"&&<p id="blocked">blocked</p>}</div>;}
const router=createRouter({routeTree:root});const qc=new QueryClient();
export default function R(){return <QueryClientProvider client={qc}><RouterProvider router={router}/></QueryClientProvider>;}
