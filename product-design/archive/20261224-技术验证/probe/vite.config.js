import react from "@vitejs/plugin-react"; import tw from "@tailwindcss/vite";
export default { plugins:[react(),tw()], worker:{format:"es"}, build:{ target:"chrome111", chunkSizeWarningLimit:9000 } };
