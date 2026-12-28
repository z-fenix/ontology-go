import { useEffect, useState } from "react";
import { isDemoLoginEnabled } from "./oidc";
import { WorkspaceRoot } from "./workspace/WorkspaceRoot";

export function App() {
  const [demoLoginEnabled, setDemoLoginEnabled] = useState(false);

  useEffect(() => {
    document.documentElement.dataset.edition = "modern";
    let cancelled = false;
    void isDemoLoginEnabled()
      .then((enabled) => {
        if (!cancelled) setDemoLoginEnabled(enabled);
      })
      .catch(() => {
        if (!cancelled) setDemoLoginEnabled(false);
      });
    return () => {
      cancelled = true;
    };
  }, []);

  return <WorkspaceRoot demoLoginEnabled={demoLoginEnabled} />;
}

export default App;
