"""Generate the Development-only collection import and Sync Streams."""
import json
from pathlib import Path

HERE = Path(__file__).parent
IDS = dict(todos="demotodos000001", countdowns="countdowns00001", tags="demotags0000001",
           withday_groups="wdgroups0000001", withday_members="wdmembers000001",
           withday_reminders="wdreminders0001", withday_invites="wdinvites0000001")
AUTH = "@request.auth.id != ''"
OWNER = "_created_by = @request.auth.id"
# An accepted invitation is the membership. Never authorize from legacy rows.
MEMBER = "(withday_invites_via_group_id.invited_user_id ?= @request.auth.id && withday_invites_via_group_id.status ?= 'accepted')"
GROUP_MEMBER = MEMBER.replace("withday_invites_via_group_id", "group_id.withday_invites_via_group_id")
GROUP_ACCESS = f"(group_id._created_by = @request.auth.id || {GROUP_MEMBER})"
READ = f"{AUTH} && ((group_id = '' && {OWNER}) || (group_id != '' && {GROUP_ACCESS}))"
ACTIVE = f"{READ} && (group_id = '' || group_id.dissolved_at = '')"
UPDATE = f"{ACTIVE} && @request.body.group_id:changed = false"
PRIVATE = f"{AUTH} && {OWNER}"
TASK = ["schedule_kind", "starts_at", "ends_at", "time_zone", "reminder", "status_at", "pinned_at", "archived_at"]
EVENT = ["calendar_type", "repeat_rule", "reminder", "pinned_at", "archived_at"]

def field(name, **kwargs):
    return dict(name=name, type="text", max=200, **{}) | kwargs

def group(required=False):
    return dict(name="group_id", type="relation", collectionId=IDS["withday_groups"],
                maxSelect=1, cascadeDelete=True, required=required)

def collection(name, fields, read, create, update, delete, indexes=None):
    result = dict(id=IDS[name], name=name, type="base",
                  fields=[dict(id=f"wd_{name[:5]}_{i:02}", **f) for i, f in enumerate(fields)],
                  listRule=read, viewRule=read, createRule=create, updateRule=update, deleteRule=delete)
    if indexes is not None:
        result["indexes"] = indexes
    return result

collections = [
    collection("withday_groups",
               [field("name", required=True, max=80), field("detail", max=2000), field("dissolved_at")],
               f"{AUTH} && ({OWNER} || {MEMBER})",
               f"{PRIVATE} && dissolved_at = ''", PRIVATE, f"{PRIVATE} && dissolved_at != ''"),
    collection("withday_invites", [group(True), field("invited_user_id", required=True, max=80),
                                   field("group_name", required=True, max=80),
                                   field("status", required=True, pattern="^(pending|accepted|declined|cancelled|revoked|left)$")],
               f"{AUTH} && (group_id._created_by = @request.auth.id || invited_user_id = @request.auth.id || (status = 'accepted' && {GROUP_ACCESS}))",
               f"{PRIVATE} && group_id._created_by = @request.auth.id && group_id.dissolved_at = '' && group_name = group_id.name && invited_user_id != @request.auth.id && status = 'pending' && @collection.users.id ?= invited_user_id",
               f"{AUTH} && @request.body.group_id:changed = false && @request.body.invited_user_id:changed = false && @request.body.group_name:changed = false && ("
               "(status = 'pending' && ((group_id._created_by = @request.auth.id && @request.body.status = 'cancelled') || "
               "(invited_user_id = @request.auth.id && (@request.body.status = 'declined' || (group_id.dissolved_at = '' && @request.body.status = 'accepted'))))) || "
               "(status = 'accepted' && ((group_id._created_by = @request.auth.id && @request.body.status = 'revoked') || "
               "(invited_user_id = @request.auth.id && @request.body.status = 'left'))))",
               None,
               ["CREATE UNIQUE INDEX idx_withday_invite_active ON withday_invites (group_id, invited_user_id) WHERE status = 'pending' OR status = 'accepted'"]),
    # Retain legacy records without giving them any authority or exposing them to clients.
    collection("withday_members", [group(True), field("user_id", required=True, max=80)],
               None, None, None, None),
    collection("withday_reminders", [
        field("record_id", required=True, max=100),
        field("kind", required=True, pattern="^(task|countdown)$"),
        field("rule", required=True, pattern="^(off|before:[0-9]{1,5}|morning:[0-9]{1,5}|at:[0-9]{1,10}|[1237])$", max=40),
    ], PRIVATE, PRIVATE,
       f"{PRIVATE} && @request.body.record_id:changed = false && @request.body.kind:changed = false", PRIVATE,
       ["CREATE UNIQUE INDEX idx_withday_reminder ON withday_reminders (_created_by, kind, record_id)"]),
    collection("todos", [group(), *map(field, TASK)], READ,
               f"{ACTIVE} && {OWNER} && (group_id = '' || tag_ids:length = 0)",
               f"{UPDATE} && ({OWNER} || @request.body.reminder:changed = false) && (group_id = '' || @request.body.tag_ids:changed = false)",
               f"{ACTIVE} && {OWNER}"),
    collection("countdowns", [group(), *map(field, EVENT)], READ,
               f"{ACTIVE} && {OWNER}", f"{UPDATE} && ({OWNER} || @request.body.reminder:changed = false)", ACTIVE),
]
allowed_groups = ("SELECT id FROM withday_groups WHERE _created_by = auth.user_id() OR "
                  "id IN (SELECT group_id FROM withday_invites WHERE invited_user_id = auth.user_id() AND status = 'accepted')")
business_scope = ("(group_id = '' AND _created_by = auth.user_id()) OR "
                  f"group_id IN ({allowed_groups})")
queries = dict(
    todos=f"SELECT id, title, note, status, completed_at, created, tag_ids, {', '.join(TASK)}, group_id, _created_by AS owner_id FROM todos WHERE {business_scope}",
    countdowns=f"SELECT id, title, note, target_date, category, color, created, {', '.join(EVENT)}, group_id, _created_by AS owner_id FROM countdowns WHERE {business_scope}",
    tags="SELECT id, name, color FROM tags WHERE _created_by = auth.user_id()",
    withday_groups=f"SELECT id, name, detail, dissolved_at, _created_by AS owner_id FROM withday_groups WHERE id IN ({allowed_groups})",
    withday_reminders="SELECT id, record_id, kind, rule FROM withday_reminders WHERE _created_by = auth.user_id()",
    withday_invites=("SELECT id, group_id, group_name, invited_user_id, status, _created_by AS inviter_id FROM withday_invites "
                     "WHERE invited_user_id = auth.user_id() OR group_id IN (SELECT id FROM withday_groups WHERE _created_by = auth.user_id()) "
                     f"OR (status = 'accepted' AND group_id IN ({allowed_groups}))"),
)

if __name__ == "__main__":
    (HERE / "collections.json").write_text(json.dumps(collections, ensure_ascii=False, indent=2) + "\n")
    (HERE / "sync-streams.yaml").write_text("version: 1\nstreams:\n" + "".join(
        f"  {name}:\n    auto_subscribe: true\n    query: |\n      {sql}\n" for name, sql in queries.items()))
