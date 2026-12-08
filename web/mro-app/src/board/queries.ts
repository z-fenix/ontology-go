export const BOARD_QUERY = `
query Board($pageSize: Int!) {
  workOrderSearch(pageSize: $pageSize, orderBy: [{ field: priority, direction: ASC }]) {
    data {
      workOrderId
      summary
      description
      status
      priority
      tailNumber
      technicianId
      dueAt
      aircraft { tailNumber model status baseAirport flightHours }
      technician { technicianId name email }
    }
    visibility
    scanLimited
  }
}`;

export const UPDATE_STATUS_MUTATION = `
mutation UpdateStatus($params: UpdateWorkOrderStatusInput!) {
  updateWorkOrderStatus(parameters: $params) {
    actionRid
    status
  }
}`;
