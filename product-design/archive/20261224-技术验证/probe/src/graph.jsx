import { ReactFlow, Handle, Position, useNodesState } from "@xyflow/react"; import { useMemo, useEffect, useState } from "react";
const N=500; const nodes=Array.from({length:N},(_,i)=>({id:""+i,type:"obj",position:{x:(i%25)*230,y:Math.floor(i/25)*110},data:{t:"SO-2026-"+(1000+i)}}));
const edges=Array.from({length:900},(_,i)=>({id:"e"+i,source:""+(i%N),target:""+((i*7+13)%N)}));
const Obj=({data})=><div className="rounded border border-slate-300 bg-white px-3 py-2 text-xs w-[180px]"><Handle type="target" position={Position.Left}/><div className="font-mono text-blue-700">{data.t}</div><div>供应订单 · 断供风险 82</div><Handle type="source" position={Position.Right}/></div>;
const types={obj:Obj};
export default function G(){ const [n,,on]=useNodesState(nodes); return <div style={{width:1400,height:780}}><ReactFlow nodes={n} onNodesChange={on} edges={edges} nodeTypes={types} fitView minZoom={0.05}/></div>; }
