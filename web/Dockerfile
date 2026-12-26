# syntax=docker/dockerfile:1
# Multi-stage Nginx static production build shared by all four frontend apps:
#   web/mro-app (:5173), web/console (:5174), web/supply-chain-app (:5175), web/enterprise-workbench (:5176)

ARG NODE_IMAGE=node:22-slim
ARG NGINX_IMAGE=nginx:1.27-alpine

FROM --platform=$BUILDPLATFORM ${NODE_IMAGE} AS build
ARG APP_DIR=web/console
ARG VITE_IAM_PUBLIC_URL=http://127.0.0.1:8087
ARG VITE_CONSOLE_URL=http://127.0.0.1:5174/
ARG VITE_MRO_URL=http://127.0.0.1:5173/
ARG VITE_SUPPLY_CHAIN_URL=http://127.0.0.1:5175/
ENV VITE_IAM_PUBLIC_URL=${VITE_IAM_PUBLIC_URL}
ENV VITE_CONSOLE_URL=${VITE_CONSOLE_URL}
ENV VITE_MRO_URL=${VITE_MRO_URL}
ENV VITE_SUPPLY_CHAIN_URL=${VITE_SUPPLY_CHAIN_URL}

WORKDIR /app
COPY ${APP_DIR}/package.json ${APP_DIR}/package-lock.json* ./
RUN if [ -f package-lock.json ]; then npm ci --no-audit --no-fund; else npm install --no-audit --no-fund --no-package-lock; fi
COPY ${APP_DIR}/ ./
# The type check of web/console alone needs about 750 MB.
ENV NODE_OPTIONS=--max-old-space-size=1536
RUN npx tsc --noEmit -p tsconfig.json && npx vite build

FROM ${NGINX_IMAGE} AS runtime
ARG NGINX_CONF=deploy/dev/nginx/console.conf
COPY ${NGINX_CONF} /etc/nginx/conf.d/default.conf
COPY --from=build /app/dist /usr/share/nginx/html
EXPOSE 80
CMD ["nginx", "-g", "daemon off;"]
