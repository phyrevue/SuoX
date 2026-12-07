//go:build linux

package main

/*
#cgo linux pkg-config: gtk+-3.0
#include <gtk/gtk.h>
#include <stdlib.h>
#include <string.h>

typedef struct {
    int min_width;
    int min_height;
} MinSizeHint;

static void apply_min_only_hint(GtkWindow *win, int min_w, int min_h) {
    GdkGeometry geom;
    memset(&geom, 0, sizeof(geom));
    geom.min_width = min_w;
    geom.min_height = min_h;
    // Omit GDK_HINT_MAX_SIZE so GTK3 sends xdg_toplevel.set_max_size(0, 0)
    // (unconstrained) instead of Wails's monitorSize cap, which breaks under
    // Wayland fractional scaling (e.g. niri).
    gtk_window_set_geometry_hints(win, NULL, &geom, GDK_HINT_MIN_SIZE);
}

static gboolean reapply_hint_idle(gpointer data) {
    GtkWindow *win = GTK_WINDOW(data);
    if (GTK_IS_WINDOW(win)) {
        int min_w = GPOINTER_TO_INT(g_object_get_data(G_OBJECT(win), "tuu-min-w"));
        int min_h = GPOINTER_TO_INT(g_object_get_data(G_OBJECT(win), "tuu-min-h"));
        apply_min_only_hint(win, min_w, min_h);
    }
    g_object_unref(win);
    return G_SOURCE_REMOVE;
}

static gboolean on_window_state_changed(GtkWidget *widget, GdkEventWindowState *event, gpointer user_data) {
    (void)user_data;
    if (event != NULL && (event->changed_mask & (GDK_WINDOW_STATE_FULLSCREEN | GDK_WINDOW_STATE_MAXIMIZED))) {
        g_object_ref(widget);
        g_idle_add(reapply_hint_idle, widget);
    }
    return FALSE;
}

static gboolean clear_max_size_idle(gpointer data) {
    MinSizeHint *hint = (MinSizeHint *)data;
    if (gdk_display_get_default() != NULL) {
        GList *toplevels = gtk_window_list_toplevels();
        for (GList *l = toplevels; l != NULL; l = l->next) {
            if (GTK_IS_WINDOW(l->data)) {
                GtkWindow *win = GTK_WINDOW(l->data);
                g_object_set_data(G_OBJECT(win), "tuu-min-w", GINT_TO_POINTER(hint->min_width));
                g_object_set_data(G_OBJECT(win), "tuu-min-h", GINT_TO_POINTER(hint->min_height));
                apply_min_only_hint(win, hint->min_width, hint->min_height);
                if (g_object_get_data(G_OBJECT(win), "tuu-hint-hooked") == NULL) {
                    g_object_set_data(G_OBJECT(win), "tuu-hint-hooked", GINT_TO_POINTER(1));
                    g_signal_connect(G_OBJECT(win), "window-state-event", G_CALLBACK(on_window_state_changed), NULL);
                }
            }
        }
        g_list_free(toplevels);
    }
    free(hint);
    return G_SOURCE_REMOVE;
}

static void schedule_clear_max_size(int min_w, int min_h) {
    if (gdk_display_get_default() == NULL) {
        return;
    }
    MinSizeHint *hint = (MinSizeHint *)malloc(sizeof(MinSizeHint));
    if (hint == NULL) {
        return;
    }
    hint->min_width = min_w;
    hint->min_height = min_h;
    g_idle_add(clear_max_size_idle, hint);
}
*/
import "C"

const (
	// Non-zero initial max size prevents Wails's Linux NewWindow() from replacing
	// 0 with GTK3's integer-scaled monitor geometry before OnDomReady clears max hints.
	defaultWindowMaxWidth  = 16384
	defaultWindowMaxHeight = 16384
)

func clearWindowMaxSizeConstraint(minWidth, minHeight int) {
	C.schedule_clear_max_size(C.int(minWidth), C.int(minHeight))
}
