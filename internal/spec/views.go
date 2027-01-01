package spec

// ViewHeaderKpi declares one headline KPI tile rendered in an ObjectView header.
type ViewHeaderKpi struct {
	Label    string  `yaml:"label" json:"label"`
	I18n     I18nMap `yaml:"i18n,omitempty" json:"i18n,omitempty"`
	Property string  `yaml:"property" json:"property"`
	Unit     string  `yaml:"unit,omitempty" json:"unit,omitempty"`
	Format   string  `yaml:"format,omitempty" json:"format,omitempty"` // text | number | currency | badge | datetime
}

// ViewPropertyGroup groups properties cleanly inside a declarative ObjectView.
type ViewPropertyGroup struct {
	Title      string   `yaml:"title" json:"title"`
	I18n       I18nMap  `yaml:"i18n,omitempty" json:"i18n,omitempty"`
	Columns    int      `yaml:"columns,omitempty" json:"columns,omitempty"`
	Properties []string `yaml:"properties" json:"properties"`
}

// ViewLinkedTable renders a linked-objects section inside an ObjectView.
type ViewLinkedTable struct {
	Title              string   `yaml:"title,omitempty" json:"title,omitempty"`
	I18n               I18nMap  `yaml:"i18n,omitempty" json:"i18n,omitempty"`
	Link               string   `yaml:"link" json:"link"`
	Columns            []string `yaml:"columns,omitempty" json:"columns,omitempty"`
	ShowEdgeProperties bool     `yaml:"showEdgeProperties,omitempty" json:"showEdgeProperties,omitempty"`
}

// ViewTimeSeriesSlot embeds a federated external timeseries chart inside an ObjectView.
type ViewTimeSeriesSlot struct {
	Title           string  `yaml:"title,omitempty" json:"title,omitempty"`
	I18n            I18nMap `yaml:"i18n,omitempty" json:"i18n,omitempty"`
	Property        string  `yaml:"property" json:"property"`
	DefaultInterval string  `yaml:"defaultInterval,omitempty" json:"defaultInterval,omitempty"`
	DefaultAgg      string  `yaml:"defaultAgg,omitempty" json:"defaultAgg,omitempty"`
}

// ObjectViewVisibilityRule declares a zero-eval property visibility predicate on an ObjectViewTab.
type ObjectViewVisibilityRule struct {
	Property string `yaml:"property" json:"property"`
	Op       string `yaml:"op" json:"op"` // eq | ne | gt | gte | lt | lte | in | contains | isEmpty | isNotEmpty | truthy | falsy
	Value    any    `yaml:"value,omitempty" json:"value,omitempty"`
}

// ObjectViewSpatialMapSlot embeds a single-object spatial map (with optional geofence) inside an ObjectViewTab.
type ObjectViewSpatialMapSlot struct {
	Title         string  `yaml:"title,omitempty" json:"title,omitempty"`
	I18n          I18nMap `yaml:"i18n,omitempty" json:"i18n,omitempty"`
	GeoProperty   string  `yaml:"geoProperty" json:"geoProperty"`
	FenceProperty string  `yaml:"fenceProperty,omitempty" json:"fenceProperty,omitempty"`
	Zoom          int     `yaml:"zoom,omitempty" json:"zoom,omitempty"`
}

// ObjectViewProcessFlowSlot embeds a single-object lifecycle trajectory / process mining view inside an ObjectViewTab.
type ObjectViewProcessFlowSlot struct {
	Title               string  `yaml:"title,omitempty" json:"title,omitempty"`
	I18n                I18nMap `yaml:"i18n,omitempty" json:"i18n,omitempty"`
	StateProperty       string  `yaml:"stateProperty,omitempty" json:"stateProperty,omitempty"`
	SLAThresholdSeconds int64   `yaml:"slaThresholdSeconds,omitempty" json:"slaThresholdSeconds,omitempty"`
	WindowDays          int     `yaml:"windowDays,omitempty" json:"windowDays,omitempty"`
}

// ObjectViewMediaPreviewSlot embeds an attachment, mediaReference property, or media set preview inside an ObjectViewTab.
type ObjectViewMediaPreviewSlot struct {
	Title    string  `yaml:"title,omitempty" json:"title,omitempty"`
	I18n     I18nMap `yaml:"i18n,omitempty" json:"i18n,omitempty"`
	Property string  `yaml:"property,omitempty" json:"property,omitempty"`
	MediaSet string  `yaml:"mediaSet,omitempty" json:"mediaSet,omitempty"`
}

// ObjectViewQuiverCardSlot embeds an inline or board-backed Quiver analytics card inside an ObjectViewTab.
type ObjectViewQuiverCardSlot struct {
	Title       string  `yaml:"title,omitempty" json:"title,omitempty"`
	I18n        I18nMap `yaml:"i18n,omitempty" json:"i18n,omitempty"`
	BoardID     string  `yaml:"boardId,omitempty" json:"boardId,omitempty"`
	CardID      string  `yaml:"cardId,omitempty" json:"cardId,omitempty"`
	CardKind    string  `yaml:"cardKind,omitempty" json:"cardKind,omitempty"` // aggregate_chart | metric | timeseries_formula
	ChartType   string  `yaml:"chartType,omitempty" json:"chartType,omitempty"`
	GroupBy     string  `yaml:"groupBy,omitempty" json:"groupBy,omitempty"`
	MetricOp    string  `yaml:"metricOp,omitempty" json:"metricOp,omitempty"`
	MetricField string  `yaml:"metricField,omitempty" json:"metricField,omitempty"`
	Formula     string  `yaml:"formula,omitempty" json:"formula,omitempty"`
	Link        string  `yaml:"link,omitempty" json:"link,omitempty"`
	Unit        string  `yaml:"unit,omitempty" json:"unit,omitempty"`
}

// ObjectViewTab declares one access-controlled, conditionally visible tab inside a 360-degree ObjectView.
type ObjectViewTab struct {
	ID                string                       `yaml:"id" json:"id"`
	Title             string                       `yaml:"title" json:"title"`
	I18n              I18nMap                      `yaml:"i18n,omitempty" json:"i18n,omitempty"`
	Icon              string                       `yaml:"icon,omitempty" json:"icon,omitempty"`
	Access            *WorkshopAccessPolicy        `yaml:"access,omitempty" json:"access,omitempty"`
	VisibleWhen       *ObjectViewVisibilityRule    `yaml:"visibleWhen,omitempty" json:"visibleWhen,omitempty"`
	PropertyGroups    []ViewPropertyGroup          `yaml:"propertyGroups,omitempty" json:"propertyGroups,omitempty"`
	LinkedTables      []ViewLinkedTable            `yaml:"linkedTables,omitempty" json:"linkedTables,omitempty"`
	TimeSeriesCharts  []ViewTimeSeriesSlot         `yaml:"timeseriesCharts,omitempty" json:"timeseriesCharts,omitempty"`
	SpatialMaps       []ObjectViewSpatialMapSlot   `yaml:"spatialMaps,omitempty" json:"spatialMaps,omitempty"`
	ProcessFlows      []ObjectViewProcessFlowSlot  `yaml:"processFlows,omitempty" json:"processFlows,omitempty"`
	MediaPreviews     []ObjectViewMediaPreviewSlot `yaml:"mediaPreviews,omitempty" json:"mediaPreviews,omitempty"`
	QuiverCards       []ObjectViewQuiverCardSlot   `yaml:"quiverCards,omitempty" json:"quiverCards,omitempty"`
	Actions           []string                     `yaml:"actions,omitempty" json:"actions,omitempty"`
	IncludeActionLogs bool                         `yaml:"includeActionLogs,omitempty" json:"includeActionLogs,omitempty"`
}

// ObjectView declares a metadata-driven 360-degree view for one ObjectType or polymorphic InterfaceType.
type ObjectView struct {
	APIName           string               `yaml:"apiName" json:"apiName"`
	DisplayName       string               `yaml:"displayName,omitempty" json:"displayName,omitempty"`
	Description       string               `yaml:"description,omitempty" json:"description,omitempty"`
	I18n              I18nMap              `yaml:"i18n,omitempty" json:"i18n,omitempty"`
	ObjectType        string               `yaml:"objectType,omitempty" json:"objectType,omitempty"`
	InterfaceType     string               `yaml:"interfaceType,omitempty" json:"interfaceType,omitempty"`
	IsDefault         bool                 `yaml:"isDefault,omitempty" json:"isDefault,omitempty"`
	HeaderKpis        []ViewHeaderKpi      `yaml:"headerKpis,omitempty" json:"headerKpis,omitempty"`
	PropertyGroups    []ViewPropertyGroup  `yaml:"propertyGroups,omitempty" json:"propertyGroups,omitempty"`
	LinkedTables      []ViewLinkedTable    `yaml:"linkedTables,omitempty" json:"linkedTables,omitempty"`
	Actions           []string             `yaml:"actions,omitempty" json:"actions,omitempty"`
	IncludeActionLogs bool                 `yaml:"includeActionLogs,omitempty" json:"includeActionLogs,omitempty"`
	TimeSeriesCharts  []ViewTimeSeriesSlot `yaml:"timeseriesCharts,omitempty" json:"timeseriesCharts,omitempty"`
	Tabs              []ObjectViewTab      `yaml:"tabs,omitempty" json:"tabs,omitempty"`
	Pos               SourcePos            `yaml:"-" json:"-"`
}

// WorkshopAccessPolicy declares server-enforced group, role, and CBAC marking access rules
// for a WorkshopApp or an individual WorkshopPage.
type WorkshopAccessPolicy struct {
	AllowedGroups    []string `yaml:"allowedGroups,omitempty" json:"allowedGroups,omitempty"`
	AllowedRoles     []string `yaml:"allowedRoles,omitempty" json:"allowedRoles,omitempty"`
	RequiredMarkings []string `yaml:"requiredMarkings,omitempty" json:"requiredMarkings,omitempty"`
}

// IsRestricted reports whether at least one access constraint is configured.
func (p *WorkshopAccessPolicy) IsRestricted() bool {
	return p != nil && (len(p.AllowedGroups) > 0 || len(p.AllowedRoles) > 0 || len(p.RequiredMarkings) > 0)
}

// WorkshopVariableAggregation configures an aggregation-backed derived variable in a WorkshopApp.
type WorkshopVariableAggregation struct {
	Op         string  `yaml:"op" json:"op"` // count | sum | avg | min | max | countDistinct | percentile
	Field      string  `yaml:"field,omitempty" json:"field,omitempty"`
	Percentile float64 `yaml:"percentile,omitempty" json:"percentile,omitempty"`
	GroupBy    string  `yaml:"groupBy,omitempty" json:"groupBy,omitempty"`
}

// WorkshopVariable declares a reactive state or read-only derived variable shared across widgets in a WorkshopApp.
type WorkshopVariable struct {
	Name           string                       `yaml:"name" json:"name"`
	Kind           string                       `yaml:"kind" json:"kind"` // objectSet | selectedObject | scalar | function | aggregation
	ObjectType     string                       `yaml:"objectType,omitempty" json:"objectType,omitempty"`
	InterfaceType  string                       `yaml:"interfaceType,omitempty" json:"interfaceType,omitempty"`
	DefaultValue   any                          `yaml:"defaultValue,omitempty" json:"defaultValue,omitempty"`
	Live           bool                         `yaml:"live,omitempty" json:"live,omitempty"`
	DebounceMs     int                          `yaml:"debounceMs,omitempty" json:"debounceMs,omitempty"`
	SyncToURL      bool                         `yaml:"syncToUrl,omitempty" json:"syncToUrl,omitempty"`
	URLParam       string                       `yaml:"urlParam,omitempty" json:"urlParam,omitempty"`
	Function       string                       `yaml:"function,omitempty" json:"function,omitempty"`
	Params         map[string]any               `yaml:"params,omitempty" json:"params,omitempty"`
	SourceVariable string                       `yaml:"sourceVariable,omitempty" json:"sourceVariable,omitempty"`
	Aggregation    *WorkshopVariableAggregation `yaml:"aggregation,omitempty" json:"aggregation,omitempty"`
}

// WorkshopBulkAction binds a multi-select bulk action button on a table/list widget to a governed ActionType.
type WorkshopBulkAction struct {
	ID            string            `yaml:"id" json:"id"`
	Label         string            `yaml:"label" json:"label"`
	I18n          I18nMap           `yaml:"i18n,omitempty" json:"i18n,omitempty"`
	ActionType    string            `yaml:"actionType" json:"actionType"`
	ObjectParam   string            `yaml:"objectParam" json:"objectParam"`
	Atomic        bool              `yaml:"atomic,omitempty" json:"atomic,omitempty"`
	Variant       string            `yaml:"variant,omitempty" json:"variant,omitempty"` // default | primary | danger | ghost | success | warning
	ParamBindings map[string]string `yaml:"paramBindings,omitempty" json:"paramBindings,omitempty"`
}

// WorkshopInlineEditColumn declares a strictly action-governed inline cell editor for one table column.
type WorkshopInlineEditColumn struct {
	Property      string            `yaml:"property" json:"property"`
	ActionType    string            `yaml:"actionType" json:"actionType"`
	ObjectParam   string            `yaml:"objectParam" json:"objectParam"`
	ValueParam    string            `yaml:"valueParam" json:"valueParam"`
	ParamBindings map[string]string `yaml:"paramBindings,omitempty" json:"paramBindings,omitempty"`
}

// WorkshopVisibilityRule declares a zero-eval conditional visibility predicate on a widget or page.
type WorkshopVisibilityRule struct {
	Variable string `yaml:"variable" json:"variable"`
	Op       string `yaml:"op" json:"op"` // eq | ne | gt | gte | lt | lte | in | contains | isEmpty | isNotEmpty | truthy | falsy
	Value    any    `yaml:"value,omitempty" json:"value,omitempty"`
}

// WorkshopPivotConfig defines a two-dimensional server-aggregated pivot_table widget.
type WorkshopPivotConfig struct {
	RowProperty    string `yaml:"rowProperty" json:"rowProperty"`
	ColumnProperty string `yaml:"columnProperty" json:"columnProperty"`
	MetricOp       string `yaml:"metricOp,omitempty" json:"metricOp,omitempty"` // count | sum | avg | min | max | countDistinct
	MetricField    string `yaml:"metricField,omitempty" json:"metricField,omitempty"`
	Unit           string `yaml:"unit,omitempty" json:"unit,omitempty"`
}

// WorkshopMetricConfig defines the aggregation displayed by a metric_card widget.
type WorkshopMetricConfig struct {
	Op    string `yaml:"op,omitempty" json:"op,omitempty"` // count | sum | avg | min | max
	Field string `yaml:"field,omitempty" json:"field,omitempty"`
	Unit  string `yaml:"unit,omitempty" json:"unit,omitempty"`
	Tone  string `yaml:"tone,omitempty" json:"tone,omitempty"`
}

// WorkshopChartConfig defines a server-aggregated general chart widget (bar, line, area, pie, donut).
type WorkshopChartConfig struct {
	ChartType   string `yaml:"chartType" json:"chartType"` // bar | line | area | pie | donut
	GroupBy     string `yaml:"groupBy" json:"groupBy"`
	MetricOp    string `yaml:"metricOp,omitempty" json:"metricOp,omitempty"` // count | sum | avg | min | max
	MetricField string `yaml:"metricField,omitempty" json:"metricField,omitempty"`
	Limit       int    `yaml:"limit,omitempty" json:"limit,omitempty"`
	SortDesc    *bool  `yaml:"sortDesc,omitempty" json:"sortDesc,omitempty"`
	Unit        string `yaml:"unit,omitempty" json:"unit,omitempty"`
	Tone        string `yaml:"tone,omitempty" json:"tone,omitempty"`
}

// WorkshopEventAction defines one declarative, strongly-typed UI event action without arbitrary JS eval.
type WorkshopEventAction struct {
	Kind             string            `yaml:"kind" json:"kind"` // navigatePage | navigateApp | setVariable | openDrawer | openActionDrawer | closeDrawer | runAction | stageAction | generateDossier | refreshObjectSet | resetFilters
	TargetApp        string            `yaml:"targetApp,omitempty" json:"targetApp,omitempty"`
	PageID           string            `yaml:"pageId,omitempty" json:"pageId,omitempty"`
	VariableBindings map[string]string `yaml:"variableBindings,omitempty" json:"variableBindings,omitempty"`
	TargetVariable   string            `yaml:"targetVariable,omitempty" json:"targetVariable,omitempty"`
	Value            string            `yaml:"value,omitempty" json:"value,omitempty"`
	FilterField      string            `yaml:"filterField,omitempty" json:"filterField,omitempty"`
	ObjectView       string            `yaml:"objectView,omitempty" json:"objectView,omitempty"`
	ActionType       string            `yaml:"actionType,omitempty" json:"actionType,omitempty"`
	ReportID         string            `yaml:"reportId,omitempty" json:"reportId,omitempty"`
	ParamBindings    map[string]string `yaml:"paramBindings,omitempty" json:"paramBindings,omitempty"`
	Title            string            `yaml:"title,omitempty" json:"title,omitempty"`
	I18n             I18nMap           `yaml:"i18n,omitempty" json:"i18n,omitempty"`
}

// WorkshopWidgetEvents binds ordered event action pipelines to widget interaction triggers.
type WorkshopWidgetEvents struct {
	OnRowClick      []WorkshopEventAction `yaml:"onRowClick,omitempty" json:"onRowClick,omitempty"`
	OnChartClick    []WorkshopEventAction `yaml:"onChartClick,omitempty" json:"onChartClick,omitempty"`
	OnCardClick     []WorkshopEventAction `yaml:"onCardClick,omitempty" json:"onCardClick,omitempty"`
	OnNodeClick     []WorkshopEventAction `yaml:"onNodeClick,omitempty" json:"onNodeClick,omitempty"`
	OnEdgeClick     []WorkshopEventAction `yaml:"onEdgeClick,omitempty" json:"onEdgeClick,omitempty"`
	OnActionSuccess []WorkshopEventAction `yaml:"onActionSuccess,omitempty" json:"onActionSuccess,omitempty"`
}

// WorkshopButtonSpec declares one trigger button inside a button_group widget.
type WorkshopButtonSpec struct {
	ID      string                `yaml:"id" json:"id"`
	Label   string                `yaml:"label" json:"label"`
	I18n    I18nMap               `yaml:"i18n,omitempty" json:"i18n,omitempty"`
	Variant string                `yaml:"variant,omitempty" json:"variant,omitempty"` // default | primary | danger | ghost | success | warning
	Icon    string                `yaml:"icon,omitempty" json:"icon,omitempty"`
	Events  []WorkshopEventAction `yaml:"events" json:"events"`
}

// WorkshopMapLayer declares one geopoint or geoshape layer overlaid inside a spatial_map widget.
type WorkshopMapLayer struct {
	ID               string  `yaml:"id" json:"id"`
	Label            string  `yaml:"label,omitempty" json:"label,omitempty"`
	I18n             I18nMap `yaml:"i18n,omitempty" json:"i18n,omitempty"`
	InputVariable    string  `yaml:"inputVariable" json:"inputVariable"`
	GeoProperty      string  `yaml:"geoProperty,omitempty" json:"geoProperty,omitempty"`
	ColorProperty    string  `yaml:"colorProperty,omitempty" json:"colorProperty,omitempty"`
	Color            string  `yaml:"color,omitempty" json:"color,omitempty"`
	Opacity          float64 `yaml:"opacity,omitempty" json:"opacity,omitempty"`
	ClusterMode      string  `yaml:"clusterMode,omitempty" json:"clusterMode,omitempty"`           // "" | none | geohash
	GeohashPrecision int     `yaml:"geohashPrecision,omitempty" json:"geohashPrecision,omitempty"` // 1..8 when clusterMode is geohash
	// Events run on a click in this layer, instead of the events of the widget.
	Events *WorkshopMapLayerEvents `yaml:"events,omitempty" json:"events,omitempty"`
}

// WorkshopMapLayerEvents are the events of one spatial_map layer. Layers show different object
// types, so an action that fits one layer often does not fit the others.
type WorkshopMapLayerEvents struct {
	OnRowClick []WorkshopEventAction `yaml:"onRowClick,omitempty" json:"onRowClick,omitempty"`
}

func (l WorkshopMapLayer) hasOwnClickEvents() bool {
	return l.Events != nil && len(l.Events.OnRowClick) > 0
}

// WorkshopQueueAction binds a governed ActionType to a triage operation (claim, reassign, resolve)
// inside an operational_queue widget.
type WorkshopQueueAction struct {
	ActionType    string            `yaml:"actionType" json:"actionType"`
	ObjectParam   string            `yaml:"objectParam" json:"objectParam"`
	AssigneeParam string            `yaml:"assigneeParam,omitempty" json:"assigneeParam,omitempty"`
	ParamBindings map[string]string `yaml:"paramBindings,omitempty" json:"paramBindings,omitempty"`
	Label         string            `yaml:"label,omitempty" json:"label,omitempty"`
	I18n          I18nMap           `yaml:"i18n,omitempty" json:"i18n,omitempty"`
}

// WorkshopOperationalQueueConfig configures SLA tracking and one-click triage actions on operational_queue.
type WorkshopOperationalQueueConfig struct {
	PriorityProperty string               `yaml:"priorityProperty,omitempty" json:"priorityProperty,omitempty"`
	SLADueProperty   string               `yaml:"slaDueProperty" json:"slaDueProperty"`
	AssigneeProperty string               `yaml:"assigneeProperty,omitempty" json:"assigneeProperty,omitempty"`
	StatusProperty   string               `yaml:"statusProperty,omitempty" json:"statusProperty,omitempty"`
	AtRiskMinutes    int                  `yaml:"atRiskMinutes,omitempty" json:"atRiskMinutes,omitempty"`
	CompletedValues  []string             `yaml:"completedValues,omitempty" json:"completedValues,omitempty"`
	ClaimAction      *WorkshopQueueAction `yaml:"claimAction,omitempty" json:"claimAction,omitempty"`
	ReassignAction   *WorkshopQueueAction `yaml:"reassignAction,omitempty" json:"reassignAction,omitempty"`
	ResolveAction    *WorkshopQueueAction `yaml:"resolveAction,omitempty" json:"resolveAction,omitempty"`
}

// WorkshopQuiverCardConfig embeds a persisted Quiver board card or inline analytics card inside a WorkshopApp,
// binding Workshop scalar/object/objectSet variables dynamically and supporting onChartClick write-back.
type WorkshopQuiverCardConfig struct {
	BoardID           string            `yaml:"boardId,omitempty" json:"boardId,omitempty"`
	CardID            string            `yaml:"cardId,omitempty" json:"cardId,omitempty"`
	CardKind          string            `yaml:"cardKind,omitempty" json:"cardKind,omitempty"` // aggregate_chart | metric | timeseries_formula
	ObjectType        string            `yaml:"objectType,omitempty" json:"objectType,omitempty"`
	InterfaceType     string            `yaml:"interfaceType,omitempty" json:"interfaceType,omitempty"`
	ChartType         string            `yaml:"chartType,omitempty" json:"chartType,omitempty"` // bar | line | area | pie | donut
	GroupBy           string            `yaml:"groupBy,omitempty" json:"groupBy,omitempty"`
	MetricOp          string            `yaml:"metricOp,omitempty" json:"metricOp,omitempty"`
	MetricField       string            `yaml:"metricField,omitempty" json:"metricField,omitempty"`
	Formula           string            `yaml:"formula,omitempty" json:"formula,omitempty"`
	Unit              string            `yaml:"unit,omitempty" json:"unit,omitempty"`
	ParameterBindings map[string]string `yaml:"parameterBindings,omitempty" json:"parameterBindings,omitempty"`
}

// WorkshopProcessFlowConfig configures a state-machine process mining bottleneck graph widget (VW016).
type WorkshopProcessFlowConfig struct {
	StateProperty       string `yaml:"stateProperty,omitempty" json:"stateProperty,omitempty"`
	SLAThresholdSeconds int64  `yaml:"slaThresholdSeconds" json:"slaThresholdSeconds"`
	WindowDays          int    `yaml:"windowDays,omitempty" json:"windowDays,omitempty"`
	TopVariantsLimit    int    `yaml:"topVariantsLimit,omitempty" json:"topVariantsLimit,omitempty"`
	TargetVariable      string `yaml:"targetVariable,omitempty" json:"targetVariable,omitempty"`
}

// WorkshopEmbeddedModuleConfig embeds another WorkshopApp (or one of its pages) as a reusable sub-module
// with strongly-typed bidirectional parent<->child variable bindings (VW018).
type WorkshopEmbeddedModuleConfig struct {
	TargetApp      string            `yaml:"targetApp" json:"targetApp"`
	PageID         string            `yaml:"pageId,omitempty" json:"pageId,omitempty"`
	InputBindings  map[string]string `yaml:"inputBindings,omitempty" json:"inputBindings,omitempty"`   // childVar -> parentVar
	OutputBindings map[string]string `yaml:"outputBindings,omitempty" json:"outputBindings,omitempty"` // childVar -> parentVar
}

// WorkshopScenarioMetricSpec declares one KPI evaluation row in a multi-scenario decision matrix (VW020).
type WorkshopScenarioMetricSpec struct {
	ID              string   `yaml:"id" json:"id"`
	Label           string   `yaml:"label" json:"label"`
	I18n            I18nMap  `yaml:"i18n,omitempty" json:"i18n,omitempty"`
	Op              string   `yaml:"op" json:"op"` // count | sum | avg | min | max | countDistinct
	Field           string   `yaml:"field,omitempty" json:"field,omitempty"`
	Unit            string   `yaml:"unit,omitempty" json:"unit,omitempty"`
	Direction       string   `yaml:"direction,omitempty" json:"direction,omitempty"` // maximize | minimize | neutral
	Weight          float64  `yaml:"weight,omitempty" json:"weight,omitempty"`
	ConstraintOp    string   `yaml:"constraintOp,omitempty" json:"constraintOp,omitempty"` // eq | ne | gt | gte | lt | lte
	ConstraintValue *float64 `yaml:"constraintValue,omitempty" json:"constraintValue,omitempty"`
}

// WorkshopScenarioMatrixConfig configures a concurrent multi-scenario KPI decision matrix widget (VW020).
type WorkshopScenarioMatrixConfig struct {
	ObjectSetVariable string                       `yaml:"objectSetVariable,omitempty" json:"objectSetVariable,omitempty"`
	MaxScenarios      int                          `yaml:"maxScenarios,omitempty" json:"maxScenarios,omitempty"` // 2..6 (default 4)
	Metrics           []WorkshopScenarioMetricSpec `yaml:"metrics" json:"metrics"`
	AllowSubmitBest   bool                         `yaml:"allowSubmitBest,omitempty" json:"allowSubmitBest,omitempty"`
}

// WorkshopCustomIframeConfig configures a sandboxed cross-origin iframe widget with a typed postMessage bridge (VW021).
type WorkshopCustomIframeConfig struct {
	IframeURL         string   `yaml:"iframeUrl" json:"iframeUrl"`
	Height            int      `yaml:"height,omitempty" json:"height,omitempty"` // 120..2400 px
	InputVariables    []string `yaml:"inputVariables,omitempty" json:"inputVariables,omitempty"`
	WritableVariables []string `yaml:"writableVariables,omitempty" json:"writableVariables,omitempty"`
	AllowedActions    []string `yaml:"allowedActions,omitempty" json:"allowedActions,omitempty"`
	AllowQueryObjects bool     `yaml:"allowQueryObjects,omitempty" json:"allowQueryObjects,omitempty"`
	AllowStageAction  bool     `yaml:"allowStageAction,omitempty" json:"allowStageAction,omitempty"`
}

// WorkshopWidget declares one reactive visual or operational widget in a WorkshopApp grid.
type WorkshopWidget struct {
	ID                     string                          `yaml:"id" json:"id"`
	Kind                   string                          `yaml:"kind" json:"kind"` // scenario_bar | scenario_matrix | filter_bar | metric_card | chart | object_table | tree_table | object_list | object_view | map | spatial_map | operational_queue | pivot_table | aip_agent | action_panel | timeseries_chart | kanban_board | gantt_timeline | editable_grid | document_preview | button_group | semantic_search | markdown_card | object_diff | quiver_card | process_flow | embedded_module | custom
	Title                  string                          `yaml:"title,omitempty" json:"title,omitempty"`
	I18n                   I18nMap                         `yaml:"i18n,omitempty" json:"i18n,omitempty"`
	ColSpan                int                             `yaml:"colSpan,omitempty" json:"colSpan,omitempty"`
	VisibleWhen            *WorkshopVisibilityRule         `yaml:"visibleWhen,omitempty" json:"visibleWhen,omitempty"`
	ObjectType             string                          `yaml:"objectType,omitempty" json:"objectType,omitempty"`
	ObjectView             string                          `yaml:"objectView,omitempty" json:"objectView,omitempty"`
	InputVariable          string                          `yaml:"inputVariable,omitempty" json:"inputVariable,omitempty"`
	OutputVariable         string                          `yaml:"outputVariable,omitempty" json:"outputVariable,omitempty"`
	ParentProperty         string                          `yaml:"parentProperty,omitempty" json:"parentProperty,omitempty"`
	MaxDepth               int                             `yaml:"maxDepth,omitempty" json:"maxDepth,omitempty"`
	MarkdownTemplate       string                          `yaml:"markdownTemplate,omitempty" json:"markdownTemplate,omitempty"`
	DiffMode               string                          `yaml:"diffMode,omitempty" json:"diffMode,omitempty"` // objects | scenario
	CompareVariable        string                          `yaml:"compareVariable,omitempty" json:"compareVariable,omitempty"`
	DiffProperties         []string                        `yaml:"diffProperties,omitempty" json:"diffProperties,omitempty"`
	Columns                []string                        `yaml:"columns,omitempty" json:"columns,omitempty"`
	EditableColumns        []string                        `yaml:"editableColumns,omitempty" json:"editableColumns,omitempty"`
	MultiSelect            bool                            `yaml:"multiSelect,omitempty" json:"multiSelect,omitempty"`
	BulkActions            []WorkshopBulkAction            `yaml:"bulkActions,omitempty" json:"bulkActions,omitempty"`
	InlineEdit             []WorkshopInlineEditColumn      `yaml:"inlineEdit,omitempty" json:"inlineEdit,omitempty"`
	FilterFields           []string                        `yaml:"filterFields,omitempty" json:"filterFields,omitempty"`
	GroupByProperty        string                          `yaml:"groupByProperty,omitempty" json:"groupByProperty,omitempty"`
	StartProperty          string                          `yaml:"startProperty,omitempty" json:"startProperty,omitempty"`
	EndProperty            string                          `yaml:"endProperty,omitempty" json:"endProperty,omitempty"`
	StartParam             string                          `yaml:"startParam,omitempty" json:"startParam,omitempty"`
	EndParam               string                          `yaml:"endParam,omitempty" json:"endParam,omitempty"`
	LaneParam              string                          `yaml:"laneParam,omitempty" json:"laneParam,omitempty"`
	Editable               bool                            `yaml:"editable,omitempty" json:"editable,omitempty"`
	StepHours              int                             `yaml:"stepHours,omitempty" json:"stepHours,omitempty"`
	StatusParam            string                          `yaml:"statusParam,omitempty" json:"statusParam,omitempty"`
	ObjectParam            string                          `yaml:"objectParam,omitempty" json:"objectParam,omitempty"`
	AttachmentProperty     string                          `yaml:"attachmentProperty,omitempty" json:"attachmentProperty,omitempty"`
	MediaSet               string                          `yaml:"mediaSet,omitempty" json:"mediaSet,omitempty"`
	GeoProperty            string                          `yaml:"geoProperty,omitempty" json:"geoProperty,omitempty"`
	GeofenceTargetVariable string                          `yaml:"geofenceTargetVariable,omitempty" json:"geofenceTargetVariable,omitempty"`
	Layers                 []WorkshopMapLayer              `yaml:"layers,omitempty" json:"layers,omitempty"`
	Queue                  *WorkshopOperationalQueueConfig `yaml:"queue,omitempty" json:"queue,omitempty"`
	AgentType              string                          `yaml:"agentType,omitempty" json:"agentType,omitempty"`
	ContextVariables       []string                        `yaml:"contextVariables,omitempty" json:"contextVariables,omitempty"`
	Pivot                  *WorkshopPivotConfig            `yaml:"pivot,omitempty" json:"pivot,omitempty"`
	Metric                 *WorkshopMetricConfig           `yaml:"metric,omitempty" json:"metric,omitempty"`
	Chart                  *WorkshopChartConfig            `yaml:"chart,omitempty" json:"chart,omitempty"`
	QuiverCard             *WorkshopQuiverCardConfig       `yaml:"quiverCard,omitempty" json:"quiverCard,omitempty"`
	ProcessFlow            *WorkshopProcessFlowConfig      `yaml:"processFlow,omitempty" json:"processFlow,omitempty"`
	EmbeddedModule         *WorkshopEmbeddedModuleConfig   `yaml:"embeddedModule,omitempty" json:"embeddedModule,omitempty"`
	ScenarioMatrix         *WorkshopScenarioMatrixConfig   `yaml:"scenarioMatrix,omitempty" json:"scenarioMatrix,omitempty"`
	CustomIframe           *WorkshopCustomIframeConfig     `yaml:"customIframe,omitempty" json:"customIframe,omitempty"`
	Events                 *WorkshopWidgetEvents           `yaml:"events,omitempty" json:"events,omitempty"`
	Buttons                []WorkshopButtonSpec            `yaml:"buttons,omitempty" json:"buttons,omitempty"`
	ActionType             string                          `yaml:"actionType,omitempty" json:"actionType,omitempty"`
	ParamBindings          map[string]string               `yaml:"paramBindings,omitempty" json:"paramBindings,omitempty"`
	TimeSeriesProperty     string                          `yaml:"timeseriesProperty,omitempty" json:"timeseriesProperty,omitempty"`
	CustomComponent        string                          `yaml:"customComponent,omitempty" json:"customComponent,omitempty"`
	Config                 map[string]any                  `yaml:"config,omitempty" json:"config,omitempty"`
}

// WorkshopPage declares one navigable page inside a multi-page WorkshopApp.
type WorkshopPage struct {
	ID          string                  `yaml:"id" json:"id"`
	Title       string                  `yaml:"title" json:"title"`
	Description string                  `yaml:"description,omitempty" json:"description,omitempty"`
	I18n        I18nMap                 `yaml:"i18n,omitempty" json:"i18n,omitempty"`
	Icon        string                  `yaml:"icon,omitempty" json:"icon,omitempty"`
	Access      *WorkshopAccessPolicy   `yaml:"access,omitempty" json:"access,omitempty"`
	VisibleWhen *WorkshopVisibilityRule `yaml:"visibleWhen,omitempty" json:"visibleWhen,omitempty"`
	Widgets     []WorkshopWidget        `yaml:"widgets" json:"widgets"`
}

// WorkshopApp declares a low-code reactive operational workbench composed of single- or multi-page Ontology widgets.
type WorkshopApp struct {
	APIName          string                `yaml:"apiName" json:"apiName"`
	DisplayName      string                `yaml:"displayName,omitempty" json:"displayName,omitempty"`
	Description      string                `yaml:"description,omitempty" json:"description,omitempty"`
	I18n             I18nMap               `yaml:"i18n,omitempty" json:"i18n,omitempty"`
	Icon             string                `yaml:"icon,omitempty" json:"icon,omitempty"`
	Navigation       string                `yaml:"navigation,omitempty" json:"navigation,omitempty"` // tabs (default) | sidebar
	EnableActionCart bool                  `yaml:"enableActionCart,omitempty" json:"enableActionCart,omitempty"`
	Access           *WorkshopAccessPolicy `yaml:"access,omitempty" json:"access,omitempty"`
	Variables        []WorkshopVariable    `yaml:"variables,omitempty" json:"variables,omitempty"`
	Pages            []WorkshopPage        `yaml:"pages,omitempty" json:"pages,omitempty"`
	Widgets          []WorkshopWidget      `yaml:"widgets,omitempty" json:"widgets,omitempty"`
	Pos              SourcePos             `yaml:"-" json:"-"`
}
