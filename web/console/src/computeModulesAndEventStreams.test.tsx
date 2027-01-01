import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import i18n from "./i18n";
import { ToastProvider } from "./design-system";
import { FunctionHostingView } from "./modules/FunctionHostingView";
import { AutomateOpsPanel, PipelineWritebackOpsPanel } from "./components/PipelineAndAutomateOpsPanel";
import type { CompiledOntology } from "./types";

const mockSession = {
  ontology: "mro",
  actor: "alice",
  groups: "sys_admin",
  token: "test-jwt",
  scenarioId: "",
};

const mockOntology: CompiledOntology = {
  apiName: "mro",
  displayName: "MRO",
  version: 1,
  objectTypes: {},
  linkTypes: {},
  actionTypes: {},
  automations: {
    nightlySweep: {
      apiName: "nightlySweep",
      displayName: "Nightly Ticket Sweep",
      enabled: true,
      trigger: {
        schedule: {
          cron: "0 2 * * *",
          executionMode: "ATOMIC_BATCH",
          maxObjectsPerRun: 250,
          objectSet: { objectType: "WorkOrder" },
        },
      },
      action: { type: "escalate", parameters: { wo: "{{object.id}}" } },
    },
    driftHeal: {
      apiName: "driftHeal",
      displayName: "Schema Drift Self-Heal",
      enabled: true,
      trigger: {
        platformEvent: {
          kinds: ["SCHEMA_DRIFT_DETECTED", "FINOPS_BUDGET_THRESHOLD"],
          minSeverity: "WARNING",
        },
      },
      effects: [{ id: "n1", kind: "notify", notify: { recipients: ["alice"], subject: "Alert" } }],
    },
  },
};

function mockFetchHandler(url: string, init?: RequestInit): Response {
  const method = (init?.method || "GET").toUpperCase();
  if (url.includes("/functions/packages")) {
    return new Response(JSON.stringify({ ontology: "mro", availableDrivers: ["DOCKER", "EXTERNAL"], packages: [] }), { status: 200 });
  }
  if (url.endsWith("/compute-modules") && method === "GET") {
    return new Response(
      JSON.stringify({
        ontology: "mro",
        availableDrivers: ["DOCKER", "EXTERNAL"],
        modules: [
          {
            id: "cmod_1",
            orgId: "default",
            ontology: "mro",
            moduleName: "route-optimizer",
            displayName: "Route Optimizer",
            driver: "DOCKER",
            imageRef: "ghcr.io/z-fenix/solver:v1",
            containerPort: 8080,
            healthPath: "/healthz",
            desiredReplicas: 2,
            cpuMillicores: 1000,
            memoryMb: 1024,
            pidsLimit: 128,
            principalId: "svc_solver",
            status: "RUNNING",
            tokenExpiresAt: "2027-01-01T16:15:00Z",
            tokenRotatedAt: "2027-01-01T16:00:00Z",
            accumulatedComputeSeconds: 325.5,
            createdAt: "2027-01-01T15:00:00Z",
            updatedAt: "2027-01-01T16:00:00Z",
            replicas: [
              {
                id: "rep_1",
                orgId: "default",
                moduleId: "cmod_1",
                ontology: "mro",
                moduleName: "route-optimizer",
                replicaIndex: 0,
                containerHandle: "cid-1",
                endpoint: "http://solver-1:8080",
                status: "HEALTHY",
                healthFailures: 0,
                restartCount: 0,
                startedAt: "2027-01-01T15:00:00Z",
                updatedAt: "2027-01-01T16:00:00Z",
              },
            ],
          },
        ],
      }),
      { status: 200 },
    );
  }
  if (url.endsWith("/compute-modules/route-optimizer") && method === "GET") {
    return new Response(
      JSON.stringify({
        module: {
          id: "cmod_1",
          orgId: "default",
          ontology: "mro",
          moduleName: "route-optimizer",
          displayName: "Route Optimizer",
          driver: "DOCKER",
          imageRef: "ghcr.io/z-fenix/solver:v1",
          containerPort: 8080,
          healthPath: "/healthz",
          desiredReplicas: 2,
          cpuMillicores: 1000,
          memoryMb: 1024,
          pidsLimit: 128,
          principalId: "svc_solver",
          status: "RUNNING",
          tokenExpiresAt: "2027-01-01T16:15:00Z",
          tokenRotatedAt: "2027-01-01T16:00:00Z",
          accumulatedComputeSeconds: 325.5,
          createdAt: "2027-01-01T15:00:00Z",
          updatedAt: "2027-01-01T16:00:00Z",
          replicas: [
            {
              id: "rep_1",
              orgId: "default",
              moduleId: "cmod_1",
              ontology: "mro",
              moduleName: "route-optimizer",
              replicaIndex: 0,
              containerHandle: "cid-1",
              endpoint: "http://solver-1:8080",
              status: "HEALTHY",
              healthFailures: 0,
              restartCount: 0,
              startedAt: "2027-01-01T15:00:00Z",
              updatedAt: "2027-01-01T16:00:00Z",
            },
          ],
        },
        audit: [],
        availableDrivers: ["DOCKER", "EXTERNAL"],
      }),
      { status: 200 },
    );
  }
  if (url.endsWith("/compute-modules/route-optimizer/rotate-token") && method === "POST") {
    return new Response(
      JSON.stringify({
        id: "cmod_1",
        orgId: "default",
        ontology: "mro",
        moduleName: "route-optimizer",
        driver: "DOCKER",
        containerPort: 8080,
        healthPath: "/healthz",
        desiredReplicas: 2,
        cpuMillicores: 1000,
        memoryMb: 1024,
        pidsLimit: 128,
        principalId: "svc_solver",
        status: "RUNNING",
        tokenExpiresAt: "2027-01-01T16:30:00Z",
        tokenRotatedAt: "2027-01-01T16:15:00Z",
        accumulatedComputeSeconds: 340.0,
        createdAt: "2027-01-01T15:00:00Z",
        updatedAt: "2027-01-01T16:15:00Z",
        replicas: [],
      }),
      { status: 200 },
    );
  }
  if (url.endsWith("/event-subscriptions") && method === "GET") {
    return new Response(
      JSON.stringify({
        subscriptions: [
          {
            apiName: "workOrderStream",
            displayName: "WorkOrder Stream",
            enabled: true,
            objectType: "WorkOrder",
            principalId: "svc_stream",
            events: ["ADDED", "MODIFIED"],
            targetKind: "stream",
            targetRef: "/api/v1/ontologies/mro/event-subscriptions/workOrderStream/stream",
            partitions: 1,
            lastOutboxId: 10,
            latestOutboxId: 12,
            lag: 2,
            deliveredCount: 10,
            droppedCount: 0,
            pendingDlq: 0,
          },
        ],
      }),
      { status: 200 },
    );
  }
  if (url.endsWith("/event-subscriptions/workOrderStream/pull") && method === "POST") {
    return new Response(
      JSON.stringify({
        ontology: "mro",
        subscription: "workOrderStream",
        consumerGroup: "console-inspector",
        startCursor: 10,
        nextCursor: 12,
        ackedCursor: 10,
        hasMore: false,
        events: [
          {
            specversion: "1.0",
            id: "mro:workOrderStream:12",
            source: "/ontologies/mro/subscriptions/workOrderStream",
            type: "com.ontology.mro.WorkOrder.added",
            subject: "WorkOrder/WO-12",
            time: "2027-01-01T16:00:00Z",
            datacontenttype: "application/json",
            outboxId: 12,
            eventType: "ADDED",
            data: { pk: "WO-12", properties: { id: "WO-12", status: "OPEN" } },
          },
        ],
      }),
      { status: 200 },
    );
  }
  if (url.endsWith("/event-subscriptions/workOrderStream/ack") && method === "POST") {
    return new Response(
      JSON.stringify({
        orgId: "default",
        ontology: "mro",
        subscriptionName: "workOrderStream",
        consumerGroup: "console-inspector",
        lastOutboxId: 12,
        ackedBy: "alice",
        deliveredCount: 1,
        updatedAt: "2027-01-01T16:01:00Z",
      }),
      { status: 200 },
    );
  }
  if (url.includes("/automations/runs") && method === "GET") {
    return new Response(
      JSON.stringify({
        automations: Object.values(mockOntology.automations || {}),
        runs: [],
      }),
      { status: 200 },
    );
  }
  return new Response(JSON.stringify({ runs: [], pipelines: [], sinks: [], entries: [], reports: [], jobs: [], automations: [] }), { status: 200 });
}

describe("Compute Modules, Inbound Event Streams, and Scheduled/PlatformEvent UI", () => {
  beforeEach(() => {
    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => mockFetchHandler(String(input), init)),
    );
  });

  afterEach(async () => {
    vi.unstubAllGlobals();
    await i18n.changeLanguage("zh-CN");
  });

  it("renders Compute Modules panel and rotates 15m JWT in both zh-CN and en-US", async () => {
    for (const lang of ["zh-CN", "en-US"] as const) {
      await i18n.changeLanguage(lang);
      const { unmount } = render(
        <ToastProvider>
          <FunctionHostingView ontology={mockOntology} session={mockSession} />
        </ToastProvider>,
      );

      const switcher = await screen.findByTestId("fnhost-mode-switcher");
      const computeBtn = switcher.querySelectorAll("button")[1];
      fireEvent.click(computeBtn);

      await screen.findByTestId("compute-modules-panel");
      await screen.findByTestId("compute-module-item-route-optimizer");
      const rotateBtn = await screen.findByTestId("compute-rotate-token-btn");
      fireEvent.click(rotateBtn);
      await waitFor(() => {
        expect(screen.getByTestId("compute-token-expiry").textContent).not.toBe("—");
      });
      unmount();
    }
  });

  it("renders EventSubscription stream inspector pull/ack and SCHEDULE ObjectSet / PLATFORM_EVENT badges", async () => {
    await i18n.changeLanguage("en-US");
    render(
      <ToastProvider>
        <PipelineWritebackOpsPanel session={mockSession} />
        <AutomateOpsPanel session={mockSession} />
      </ToastProvider>,
    );

    await screen.findByTestId("eventsub-stream-inspector");
    fireEvent.click(screen.getByTestId("eventsub-stream-pull-btn"));
    await screen.findByText("com.ontology.mro.WorkOrder.added");

    fireEvent.click(screen.getByTestId("eventsub-stream-ack-btn"));
    await waitFor(() => {
      expect(screen.getByTestId("eventsub-stream-cursor-summary").textContent).toContain("12");
    });

    expect(await screen.findByText("SCHEDULE · ObjectSet")).toBeTruthy();
    expect(await screen.findByText("PLATFORM_EVENT")).toBeTruthy();
  });
});
