// Shapes returned by the GraphQL gateway and query-service's REST semantic search. These mirror
// the ontology by hand (there is no generated SDK checked in: `ontoctl sdk generate` writes one
// as a build artifact, see examples/sdk/ and runtimes/README.md) — if the example ontology
// changes, these need to change with it.

export type WorkOrderStatus = "OPEN" | "IN_PROGRESS" | "DONE" | "CANCELLED";

export interface WorkOrder {
  workOrderId: string;
  summary: string;
  description: string | null;
  status: WorkOrderStatus;
  priority: number | null;
  tailNumber: string;
  technicianId: string | null;
  dueAt: string | null;
  aircraft: Aircraft | null;
  technician: Technician | null;
}

export interface Aircraft {
  tailNumber: string;
  model: string | null;
  status: string | null;
  flightHours: number | null;
  baseAirport: string | null;
}

export interface Technician {
  technicianId: string;
  name: string;
  email: string;
}

export interface Page<T> {
  data: T[];
  nextPageToken: string | null;
  visibility: string | null;
  scanLimited: boolean | null;
}

export interface ActionResult {
  actionRid: string | null;
  status: string | null;
  edits: unknown;
}

// One hit of query-service's POST /api/v1/ontologies/{ont}/objects/{type}/search/semantic.
export interface SemanticHit {
  type: string;
  pk: string;
  score: number;
  properties: Record<string, unknown>;
}
