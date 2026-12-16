export interface GeoPoint {
  lat: number;
  lon: number;
}

export interface ObjectView<P = Record<string, unknown>> {
  type: string;
  pk: string;
  rid: string;
  version: number;
  properties: P;
  __redacted?: string[];
}

export interface PlantProps {
  plantId: string;
  facilityName: string;
  region: string;
  country: string;
  city: string;
  location?: GeoPoint;
  status: string;
  utilizationPct?: number;
  dailyOutputTarget?: number;
  telemetry?: { lineHealth?: string; powerStatus?: string; activeShifts?: number };
  activeAlertCount?: number;
  atRiskOrderCount?: number;
}

export interface WarehouseProps {
  warehouseId: string;
  facilityName: string;
  region: string;
  country: string;
  city: string;
  location?: GeoPoint;
  status: string;
  capacitySqft?: number;
  hubTier?: string;
  managerEmail?: string;
  operatingCostUsd?: number | null;
  totalOnHandUnits?: number;
}

export interface MaterialProps {
  materialId: string;
  sku: string;
  materialName: string;
  category: string;
  criticalityTier: string;
  leadTimeDays?: number;
  unitCostUsd?: number | null;
  specSheet?: { weightKg?: number; dualSourced?: boolean; originCountry?: string };
}

export interface InventoryPositionProps {
  positionId: string;
  warehouseId: string;
  materialId: string;
  onHandQty: number;
  allocatedQty: number;
  safetyStockQty: number;
  reorderPoint?: number;
  availableQty?: number;
  warehouseName?: string;
  materialName?: string;
}

export interface SupplyOrderProps {
  orderId: string;
  orderNumber: string;
  customerName: string;
  plantId: string;
  materialId: string;
  requestedQty: number;
  requestedDate?: string;
  priority: string;
  status: string;
  shortageRiskScore?: number;
  totalValueUsd?: number | null;
  plantName?: string;
  materialName?: string;
}

export interface ShipmentProps {
  shipmentId: string;
  trackingNumber: string;
  carrierName: string;
  transportMode: string;
  status: string;
  region: string;
  location?: GeoPoint;
  originWarehouseId: string;
  destinationPlantId: string;
  materialId: string;
  orderId?: string;
  quantity: number;
  delayHours?: number;
  etaHours?: number;
  routeMetrics?: { originHub?: string; destHub?: string; customsStatus?: string; vesselOrFlight?: string };
  orderNumber?: string;
}

export interface SupplyAlertProps {
  alertId: string;
  title: string;
  disruptionType: string;
  severity: string;
  status: string;
  region: string;
  plantId?: string;
  orderId?: string;
  shipmentId?: string;
  materialId?: string;
  assignedTo?: string;
  rootCause?: string;
  resolutionNote?: string;
  impactSummary?: {
    revenueAtRiskUsd?: number;
    delayedUnits?: number;
    delayHours?: number;
    affectedLine?: string;
  };
  orderNumber?: string;
  plantName?: string;
}

export interface DisruptionImpactOutput {
  riskScore: number;
  revenueAtRiskUsd: number;
  shortageUnits: number;
  bestBackupPositionId?: string;
  bestBackupWarehouseId?: string;
  bestBackupWarehouseName?: string;
  availableBackupQty: number;
  estimatedRecoveryHours: number;
  recommendedAction: string;
}

export interface ResilienceKpisOutput {
  region: string;
  totalOrders: number;
  atRiskOrders: number;
  openAlerts: number;
  criticalAlerts: number;
  delayedShipments: number;
  avgDelayHours: number;
  totalRevenueAtRiskUsd: number;
  networkFillRatePct: number;
}

export interface ScenarioMeta {
  scenarioId: string;
  ontology: string;
  baseOntologyVersion: number;
  name: string;
  description?: string;
  status: "OPEN" | "PENDING_APPROVAL" | "COMMITTED" | "DISCARDED" | "SCHEMA_OUTDATED";
  createdBy: string;
  createdAt: string;
  updatedAt: string;
}

export interface ScenarioDetail extends ScenarioMeta {
  steps: Array<{
    seq: number;
    actionRid: string;
    actionType: string;
    actorId: string;
    parameters: Record<string, unknown>;
    createdAt: string;
  }>;
  objects: Array<{
    objectType: string;
    objectPk: string;
    op: "CREATE" | "MODIFY" | "DELETE";
    propsDelta?: Record<string, unknown>;
    fullProps?: Record<string, unknown>;
  }>;
  pendingEffects?: Array<{
    kind: string;
    name: string;
    mode: string;
    notifyTo?: string | string[];
    url?: string;
  }>;
}

export interface ContextResult {
  nodes: Array<{ type: string; pk: string; rid: string; hop: number; title?: string; properties: Record<string, unknown> }>;
  edges: Array<{ from: { type: string; pk: string }; link: string; to: { type: string; pk: string } }>;
  markdown: string;
  usedTokens: number;
  maxTokens: number;
  truncated: boolean;
}
