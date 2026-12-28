// The addresses of this deployment, as a browser reaches them. /config.js sets them when the page loads, so that one
// build serves every deployment. Where they are missing, those of the build apply (VITE_*).
export interface Deployment {
  iamPublicUrl?: string;
  mapTileUrl?: string;
  portalUrl?: string;
  enterpriseWorkbenchUrl?: string;
  mroUrl?: string;
  supplyChainUrl?: string;
}

declare global {
  interface Window {
    ontologyConfig?: Deployment;
  }
}

export const deployment: Deployment = window.ontologyConfig ?? {};
