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

// ObjectView declares a metadata-driven 360-degree view for one ObjectType.
type ObjectView struct {
	APIName           string               `yaml:"apiName" json:"apiName"`
	DisplayName       string               `yaml:"displayName,omitempty" json:"displayName,omitempty"`
	Description       string               `yaml:"description,omitempty" json:"description,omitempty"`
	I18n              I18nMap              `yaml:"i18n,omitempty" json:"i18n,omitempty"`
	ObjectType        string               `yaml:"objectType" json:"objectType"`
	IsDefault         bool                 `yaml:"isDefault,omitempty" json:"isDefault,omitempty"`
	HeaderKpis        []ViewHeaderKpi      `yaml:"headerKpis,omitempty" json:"headerKpis,omitempty"`
	PropertyGroups    []ViewPropertyGroup  `yaml:"propertyGroups,omitempty" json:"propertyGroups,omitempty"`
	LinkedTables      []ViewLinkedTable    `yaml:"linkedTables,omitempty" json:"linkedTables,omitempty"`
	Actions           []string             `yaml:"actions,omitempty" json:"actions,omitempty"`
	IncludeActionLogs bool                 `yaml:"includeActionLogs,omitempty" json:"includeActionLogs,omitempty"`
	TimeSeriesCharts  []ViewTimeSeriesSlot `yaml:"timeseriesCharts,omitempty" json:"timeseriesCharts,omitempty"`
	Pos               SourcePos            `yaml:"-" json:"-"`
}

// WorkshopVariable declares a reactive state variable shared across widgets in a WorkshopApp.
type WorkshopVariable struct {
	Name         string `yaml:"name" json:"name"`
	Kind         string `yaml:"kind" json:"kind"` // objectSet | selectedObject | scalar
	ObjectType   string `yaml:"objectType,omitempty" json:"objectType,omitempty"`
	DefaultValue any    `yaml:"defaultValue,omitempty" json:"defaultValue,omitempty"`
}

// WorkshopMetricConfig defines the aggregation displayed by a metric_card widget.
type WorkshopMetricConfig struct {
	Op    string `yaml:"op,omitempty" json:"op,omitempty"` // count | sum | avg | min | max
	Field string `yaml:"field,omitempty" json:"field,omitempty"`
	Unit  string `yaml:"unit,omitempty" json:"unit,omitempty"`
	Tone  string `yaml:"tone,omitempty" json:"tone,omitempty"`
}

// WorkshopWidget declares one reactive visual or operational widget in a WorkshopApp grid.
type WorkshopWidget struct {
	ID                 string                `yaml:"id" json:"id"`
	Kind               string                `yaml:"kind" json:"kind"` // scenario_bar | filter_bar | metric_card | object_table | object_view | map | action_panel | timeseries_chart | kanban_board | gantt_timeline | editable_grid | document_preview | custom
	Title              string                `yaml:"title,omitempty" json:"title,omitempty"`
	I18n               I18nMap               `yaml:"i18n,omitempty" json:"i18n,omitempty"`
	ColSpan            int                   `yaml:"colSpan,omitempty" json:"colSpan,omitempty"`
	ObjectType         string                `yaml:"objectType,omitempty" json:"objectType,omitempty"`
	InputVariable      string                `yaml:"inputVariable,omitempty" json:"inputVariable,omitempty"`
	OutputVariable     string                `yaml:"outputVariable,omitempty" json:"outputVariable,omitempty"`
	Columns            []string              `yaml:"columns,omitempty" json:"columns,omitempty"`
	EditableColumns    []string              `yaml:"editableColumns,omitempty" json:"editableColumns,omitempty"`
	FilterFields       []string              `yaml:"filterFields,omitempty" json:"filterFields,omitempty"`
	GroupByProperty    string                `yaml:"groupByProperty,omitempty" json:"groupByProperty,omitempty"`
	StartProperty      string                `yaml:"startProperty,omitempty" json:"startProperty,omitempty"`
	EndProperty        string                `yaml:"endProperty,omitempty" json:"endProperty,omitempty"`
	StatusParam        string                `yaml:"statusParam,omitempty" json:"statusParam,omitempty"`
	ObjectParam        string                `yaml:"objectParam,omitempty" json:"objectParam,omitempty"`
	AttachmentProperty string                `yaml:"attachmentProperty,omitempty" json:"attachmentProperty,omitempty"`
	MediaSet           string                `yaml:"mediaSet,omitempty" json:"mediaSet,omitempty"`
	Metric             *WorkshopMetricConfig `yaml:"metric,omitempty" json:"metric,omitempty"`
	ActionType         string                `yaml:"actionType,omitempty" json:"actionType,omitempty"`
	ParamBindings      map[string]string     `yaml:"paramBindings,omitempty" json:"paramBindings,omitempty"`
	TimeSeriesProperty string                `yaml:"timeseriesProperty,omitempty" json:"timeseriesProperty,omitempty"`
	CustomComponent    string                `yaml:"customComponent,omitempty" json:"customComponent,omitempty"`
	Config             map[string]any        `yaml:"config,omitempty" json:"config,omitempty"`
}

// WorkshopApp declares a low-code reactive operational workbench page composed of Ontology widgets.
type WorkshopApp struct {
	APIName     string             `yaml:"apiName" json:"apiName"`
	DisplayName string             `yaml:"displayName,omitempty" json:"displayName,omitempty"`
	Description string             `yaml:"description,omitempty" json:"description,omitempty"`
	I18n        I18nMap            `yaml:"i18n,omitempty" json:"i18n,omitempty"`
	Icon        string             `yaml:"icon,omitempty" json:"icon,omitempty"`
	Variables   []WorkshopVariable `yaml:"variables,omitempty" json:"variables,omitempty"`
	Widgets     []WorkshopWidget   `yaml:"widgets" json:"widgets"`
	Pos         SourcePos          `yaml:"-" json:"-"`
}
