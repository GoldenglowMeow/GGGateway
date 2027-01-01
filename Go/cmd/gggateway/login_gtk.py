"""Isolated optional GTK login helper embedded in the Linux executable."""
import json
import os
import sys
from urllib.parse import urlsplit

import gi

gi.require_version("Gtk", "3.0")
gi.require_version("WebKit2", "4.1")
gi.require_version("Soup", "3.0")
if sys.argv[1:] == ["check"]:
    from gi.repository import Gtk
    sys.exit(0 if Gtk.init_check()[0] else 1)
if len(sys.argv) != 4 or sys.argv[1] != "login" or sys.stdin.readline() != "GGGateway login\n":
    sys.exit(1)

from gi.repository import GLib, Gtk, WebKit2

if not Gtk.init_check()[0]:
    sys.exit(1)

studio = "aistudio.google.com"
regions = set(sys.argv[3].split())
studio_url = "https://aistudio.google.com/prompts/new_chat"
navigation_id = 0
load_failed = False


def record(stage, site_name="", code=0, status=0):
    # Never send page URLs, descriptions, cookies or JS output into the log.
    entry = dict(stage=stage, host=site_name, id=navigation_id, gtkError=code, http=status)
    print("GG_LOGIN " + json.dumps(entry), file=sys.stderr, flush=True)



context = WebKit2.WebContext.new_ephemeral()
view = WebKit2.WebView.new_with_context(context)
view.get_settings().set_enable_developer_extras(False)
manager = context.get_cookie_manager()
window = Gtk.Window(title="网页登录 · GG Gateway")
window.set_default_size(910, 720)
window.set_position(Gtk.WindowPosition.CENTER)
layout = Gtk.Box(orientation=Gtk.Orientation.VERTICAL)
bar = Gtk.Box(spacing=12, border_width=12)
site = Gtk.Label(label="正在打开 Google 登录页…", xalign=0)
site.set_ellipsize(3)
go_studio = Gtk.Button.new_with_label("前往 AI Studio")
cancel = Gtk.Button.new_with_label("取消")
save = Gtk.Button.new_with_label("完成并保存")
save.set_sensitive(False)
save.get_style_context().add_class("suggested-action")
bar.pack_start(site, True, True, 0)
bar.pack_end(save, False, False, 0)
bar.pack_end(cancel, False, False, 0)
bar.pack_end(go_studio, False, False, 0)
layout.pack_start(bar, False, False, 0)
layout.pack_start(view, True, True, 0)
window.add(layout)
result = {}
saving = False


def host(uri):
    try:
        url = urlsplit(uri or "")
        if url.scheme == "https" and url.port in (None, 443) and url.username is None:
            return url.hostname or ""
    except ValueError:
        pass
    return ""


def permitted(uri):
    name = host(uri)
    if not name:
        return False
    if name == "google.com" or name.endswith(".google.com") or name == "accounts.youtube.com":
        return True
    path = urlsplit(uri).path
    if name in ("recaptcha.net", "www.recaptcha.net"):
        return path.startswith("/recaptcha/")
    service, _, region = name.partition(".google.")
    return region in regions and (service in ("accounts", "consent", "myaccount") or
                                  service == "www" and path.startswith(("/accounts/", "/sorry/", "/recaptcha/")))


def navigation(_, decision, kind):
    if kind == WebKit2.PolicyDecisionType.NEW_WINDOW_ACTION:
        record("popup", host(decision.get_navigation_action().get_request().get_uri()))
        decision.ignore()
        return True
    if kind == WebKit2.PolicyDecisionType.NAVIGATION_ACTION:
        uri = decision.get_navigation_action().get_request().get_uri()
        if uri != "about:blank" and not permitted(uri):
            record("blocked", host(uri))
            decision.ignore()
            return True
    return False


def update_site(*_):
    current = host(view.get_uri())
    site.set_text(current or "正在打开 Google 登录页…")
    save.set_sensitive(not saving and current == studio and not load_failed)
    go_studio.set_sensitive(not saving and (current != studio or load_failed))


def load_event(_, event):
    global navigation_id, load_failed
    current = host(view.get_uri())
    if event == WebKit2.LoadEvent.STARTED:
        navigation_id += 1
        load_failed = False
        record("start", current)
    elif event == WebKit2.LoadEvent.REDIRECTED:
        record("redirect", current)
    elif event == WebKit2.LoadEvent.FINISHED and not load_failed:
        resource = view.get_main_resource()
        response = resource.get_response() if resource else None
        status = response.get_status_code() if response else 0
        load_failed = status >= 400
        record("failed" if load_failed else "loaded", current, status=status)
    update_site()


def load_error(_, event, uri, error):
    global load_failed
    if error.matches(WebKit2.network_error_quark(), WebKit2.NetworkError.CANCELLED):
        load_failed = True
        record("cancel", host(uri), code=error.code)
        return False
    load_failed = True
    record("failed", host(uri), code=error.code)
    update_site()
    return False


def open_studio(_):
    if not saving:
        record("studio", studio)
        view.load_uri(studio_url)


def terminated(*_):
    record("terminated")
    window.destroy()


def read_session(source, task, uri):
    global saving
    cookies = []
    try:
        for cookie in source.get_cookies_finish(task):
            domain = cookie.get_domain()
            expiry = cookie.get_expires()
            cookies.append(dict(Name=cookie.get_name(), Value=cookie.get_value(),
                                Domain=domain, HostOnly=domain == studio,
                                Path=cookie.get_path(), Expires=expiry.to_unix() if expiry else 0))
    except GLib.Error:
        cookies.clear()
    if view.get_uri() == uri and host(uri) == studio and any(
            row["Name"] in ("SAPISID", "__Secure-1PAPISID", "__Secure-3PAPISID")
            and row["Value"] and row["Domain"].lstrip(".") == "google.com" for row in cookies):
        result.update(URL=uri, Cookies=cookies)
        window.destroy()
    else:
        saving = False
        cancel.set_sensitive(True)
        record("missing")
        update_site()
        site.set_text("请先完成 Google 登录，进入 AI Studio 后再保存。")


def finish(_):
    global saving
    uri = view.get_uri()
    if host(uri) != studio or saving or load_failed:
        return
    saving = True
    record("save")
    cancel.set_sensitive(False)
    save.set_sensitive(False)
    go_studio.set_sensitive(False)
    manager.get_cookies(studio_url, None, read_session, uri)


def request_close(*_):
    if saving:
        return True
    if host(view.get_uri()) == studio and not load_failed and not view.is_loading():
        dialog = Gtk.MessageDialog(
            transient_for=window, modal=True, destroy_with_parent=True,
            message_type=Gtk.MessageType.WARNING, text="登录状态尚未保存")
        dialog.format_secondary_text("直接退出将不会保存本次登录。确定退出吗？")
        dialog.add_button("继续登录", Gtk.ResponseType.CANCEL)
        dialog.add_button("直接退出", Gtk.ResponseType.YES)
        dialog.set_default_response(Gtk.ResponseType.CANCEL)
        answer = dialog.run()
        dialog.destroy()
        if answer != Gtk.ResponseType.YES:
            return True
    window.destroy()
    return True


view.connect("decide-policy", navigation)
view.connect("notify::uri", update_site)
view.connect("load-changed", load_event)
view.connect("load-failed", load_error)
view.connect("web-process-terminated", terminated)
go_studio.connect("clicked", open_studio)
save.connect("clicked", finish)
cancel.connect("clicked", request_close)
window.connect("delete-event", request_close)
window.connect("destroy", lambda *_: Gtk.main_quit())
window.show_all()
record("window")
view.load_uri(sys.argv[2])
Gtk.main()
json.dump(result, sys.stdout)
sys.stdout.flush()
# WebKit and PyGObject may finalize GTK objects after the main loop is gone.
# The one-window helper has no persistent state or pending writes.
os._exit(0)
