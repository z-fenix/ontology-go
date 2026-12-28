// The addresses of this deployment, as a browser reaches them. /config.js sets them when the page loads.
export interface Deployment {
  iamPublicUrl?: string;
  portalUrl?: string;
  consoleUrl?: string;
  mroUrl?: string;
  supplyChainUrl?: string;
}

declare global {
  interface Window {
    ontologyConfig?: Deployment;
  }
}

export const deployment: Deployment = window.ontologyConfig ?? {};
