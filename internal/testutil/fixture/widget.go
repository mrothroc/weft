package fixture

const (
	EntityKindWidget = "widget"

	WidgetStatusPending  = "pending"
	WidgetStatusTracking = "tracking"
	WidgetStatusArchived = "archived"

	// DefaultFixturePriority is the work-item priority the fixture queue
	// adapter stamps on leased items. Named so the value is not a bare magic
	// number at the call site.
	DefaultFixturePriority = 4
)

type Widget struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Color  string `json:"color"`
	Status string `json:"status"`
}

func NewWidget(id, name, color string) Widget {
	return Widget{
		ID:     id,
		Name:   name,
		Color:  color,
		Status: WidgetStatusPending,
	}
}
