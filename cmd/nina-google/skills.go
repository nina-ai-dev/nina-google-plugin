package main

import (
	"context"
	"encoding/json"
	"strings"
	"time"
)

// Her agenda skill (nina-live app/skills.go; nina-narratives methodology/SKILLS-AND-PROVIDERS.md): this plugin provides
// it (plugin.yaml provides: agenda), so her agenda domain and her read tools reach Google's calendars and task lists
// through these tools, hers only (nina_*: never her tasks'). Her mail skill is the nina_mail_* tools (main.go).

func (s *Server) agendaTools() []tool {
	text := func(v any, err error) (string, error) {
		if err != nil {
			return "", err
		}
		b, _ := json.Marshal(v)
		return string(b), nil
	}
	type named struct{ ID, Name string }
	return []tool{
		{"nina_agenda_names", "Nina's agenda: the task lists and calendars (hers, not her tasks').", props(nil, nil),
			func(ctx context.Context, a Agenda, _ map[string]any) (string, error) {
				ls, err := a.TaskLists(ctx)
				lists := []named{}
				for _, l := range ls {
					lists = append(lists, named{l.ID, l.Title})
				}
				cal := s.Calendar
				if cal == "" {
					cal = "primary"
				}
				return text(map[string]any{"Lists": lists, "Calendars": []named{{cal, "Google Calendar"}}}, err)
			}},
		{"nina_agenda_items", "Nina's agenda: a list's open items.", props([]string{"id"}, map[string]string{"id": "the list"}),
			func(ctx context.Context, a Agenda, args map[string]any) (string, error) {
				ts, err := a.Tasks(ctx, str(args, "id"))
				items := []string{}
				for _, t := range ts {
					items = append(items, t.Title)
				}
				return text(map[string]any{"Items": items}, err)
			}},
		{"nina_agenda_events", "Nina's agenda: a calendar's coming events.",
			props([]string{"id"}, map[string]string{"id": "the calendar", "days": "how many days", "n": "how many"}),
			func(ctx context.Context, a Agenda, args map[string]any) (string, error) {
				days, n := 7, 20
				if v, ok := args["days"].(float64); ok {
					days = int(v)
				}
				if v, ok := args["n"].(float64); ok {
					n = int(v)
				}
				ev, err := a.Events(ctx, str(args, "id"), time.Duration(max(1, min(days, 60)))*24*time.Hour, max(1, min(n, 50)))
				if ev == nil {
					ev = []string{}
				}
				return text(map[string]any{"Events": ev}, err)
			}},
		{"nina_agenda_add", "Nina's agenda: an item on a list (her rules decided it).",
			props([]string{"id", "summary"}, map[string]string{"id": "the list", "summary": "the item", "due": "YYYY-MM-DD", "note": "her mark"}),
			func(ctx context.Context, a Agenda, args map[string]any) (string, error) {
				return text(map[string]any{}, a.AddItem(ctx, str(args, "id"), str(args, "summary"), str(args, "due"), str(args, "note")))
			}},
		{"nina_agenda_remove", "Nina's agenda: an item off a list, by its name on it (her rules decided it).",
			props([]string{"id", "item"}, map[string]string{"id": "the list", "item": "the item"}),
			func(ctx context.Context, a Agenda, args map[string]any) (string, error) {
				return text(map[string]any{}, a.RemoveItem(ctx, str(args, "id"), str(args, "item")))
			}},
		{"nina_agenda_event", "Nina's agenda: an event in a calendar, local times \"YYYY-MM-DD HH:MM:SS\" (her rules decided it).",
			props([]string{"id", "summary", "start", "end"}, map[string]string{"id": "the calendar", "summary": "its title",
				"start": "its start", "end": "its end", "note": "her mark"}),
			func(ctx context.Context, a Agenda, args map[string]any) (string, error) {
				start, end := strings.TrimSpace(str(args, "start")), strings.TrimSpace(str(args, "end"))
				return text(map[string]any{}, a.CreateEvent(ctx, str(args, "id"), str(args, "summary"), start, end, str(args, "note")))
			}},
	}
}
