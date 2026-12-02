# TypeScript function runtime (Node 22.6+ runs .ts files with --experimental-strip-types).
#   docker build -t ontology-runtime-typescript runtimes/typescript
# The image serves example_functions.ts. For your own functions, build FROM this image, COPY your
# module next to runtime.ts and override CMD, e.g.:
#   FROM ontology-runtime-typescript
#   COPY my_functions.ts /app/
#   CMD ["node", "--experimental-strip-types", "/app/my_functions.ts"]
FROM node:22-slim
ENV NODE_ENV=production PORT=9200
WORKDIR /app
COPY runtime.ts example_functions.ts /app/
USER node
EXPOSE 9200
HEALTHCHECK --interval=30s --timeout=3s CMD ["node", "-e", "fetch('http://127.0.0.1:'+(process.env.PORT||9200)+'/healthz').then(r=>process.exit(r.ok?0:1),()=>process.exit(1))"]
CMD ["node", "--experimental-strip-types", "/app/example_functions.ts"]
