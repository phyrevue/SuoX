//go:build linux && webkit2_41

package main

/*
#cgo linux pkg-config: gtk+-3.0 webkit2gtk-4.1
#include <gtk/gtk.h>
#include <webkit2/webkit2.h>
#include <stdlib.h>
#include <string.h>

static void tune_webkit_view(WebKitWebView *view) {
#if WEBKIT_CHECK_VERSION(2, 42, 0)
    if (g_object_get_data(G_OBJECT(view), "tuu-webkit-tuned") != NULL) {
        return;
    }
    g_object_set_data(G_OBJECT(view), "tuu-webkit-tuned", GINT_TO_POINTER(1));

    const char *keep_damage = getenv("SUOX_KEEP_WEBKIT_DAMAGE");
    if (keep_damage != NULL && strcmp(keep_damage, "1") == 0) {
        return;
    }

    WebKitSettings *settings = webkit_web_view_get_settings(view);
    if (settings == NULL) {
        return;
    }

    // WebKitGTK 2.54 enables Skia damage-driven partial compositing by default
    // (UseDamagingInformationForCompositing / UnifyDamagedRegions). Under Wayland
    // fractional scaling (e.g. niri), partial damage regions can leave input carets
    // visually stuck on the left edge or skip small incremental repaints.
    WebKitFeatureList *features = webkit_settings_get_all_features();
    if (features == NULL) {
        return;
    }
    gsize len = webkit_feature_list_get_length(features);
    for (gsize i = 0; i < len; i++) {
        WebKitFeature *feat = webkit_feature_list_get(features, i);
        if (feat == NULL) {
            continue;
        }
        const gchar *id = webkit_feature_get_identifier(feat);
        if (id != NULL &&
            (strcmp(id, "UseDamagingInformationForCompositing") == 0 ||
             strcmp(id, "UnifyDamagedRegions") == 0)) {
            webkit_settings_set_feature_enabled(settings, feat, FALSE);
        }
    }
    webkit_feature_list_unref(features);
#else
    (void)view;
#endif
}

static void walk_widget_for_webview(GtkWidget *widget) {
    if (widget == NULL) {
        return;
    }
    if (WEBKIT_IS_WEB_VIEW(widget)) {
        tune_webkit_view(WEBKIT_WEB_VIEW(widget));
    }
    if (GTK_IS_CONTAINER(widget)) {
        GList *children = gtk_container_get_children(GTK_CONTAINER(widget));
        for (GList *l = children; l != NULL; l = l->next) {
            walk_widget_for_webview(GTK_WIDGET(l->data));
        }
        g_list_free(children);
    }
}

static gboolean configure_webkit_rendering_idle(gpointer data) {
    (void)data;
    if (gdk_display_get_default() != NULL) {
        GList *toplevels = gtk_window_list_toplevels();
        for (GList *l = toplevels; l != NULL; l = l->next) {
            walk_widget_for_webview(GTK_WIDGET(l->data));
        }
        g_list_free(toplevels);
    }
    return G_SOURCE_REMOVE;
}

static void schedule_configure_webkit_rendering(void) {
    if (gdk_display_get_default() == NULL) {
        return;
    }
    g_idle_add(configure_webkit_rendering_idle, NULL);
}
*/
import "C"

func configureWebKitRendering() {
	C.schedule_configure_webkit_rendering()
}
