# Google Workspace entities and operations

This inventory covers the nine generally available Workspace MCP product servers. Each operation is qualified by its server. The published full endpoint and the self-only variant have different tool sets. At connection time use initialize and tools/list to establish actual capabilities, scopes and approval requirements. The reference describes data returned by tools. A protocol resources/list inventory for Nina's account has not been observed. Classroom and Universal Search require preview enrollment. Photos and YouTube have no entries in this Workspace catalog. [Google tool and schema index](https://developers.google.com/workspace/guides/mcp-server-tools)

| Server | Reads | Changes account or shared state |
|---|---|---|
| Gmail | get_draft, get_message, get_thread, list_drafts, list_filters, list_labels, search_threads | apply_sensitive_message_label, apply_sensitive_thread_label, create_draft, create_filter, create_label, forward, label_message, label_thread, mark_message_spam, mark_thread_spam, reply, send_message, trash_message, trash_thread, unlabel_message, unlabel_thread, unmark_message_spam, unmark_thread_spam, untrash_message, untrash_thread, update_draft, update_label, update_message_labels |
| Drive | download_file_content, get_file_metadata, get_file_permissions, get_shared_drive_metadata, list_file_revisions, list_recent_files, list_shared_drives, read_file_content, search_files | copy_file, create_file, request_access, trash_file, update_file, upload_file_revision |
| Docs | read_doc | update_doc |
| Sheets | get_spreadsheet, get_values | append_values, batch_clear_values, copy_sheet_to_another_spreadsheet, insert_dimension, update_formulas, update_spreadsheet, update_values |
| Slides | read_presentation, read_slide_page, read_slide_page_thumbnail | update_presentation |
| Calendar | get_event, list_calendars, list_events, search_events, suggest_time | create_event, delete_event, respond_to_event, update_event |
| Chat | get_notification_settings, list_memberships, list_messages, search_conversations, search_messages | mark_as_read, mark_as_unread, send_message, update_notification_settings |
| Tasks | get_task, list_task_lists, list_tasks | complete_task, create_task, delete_task, uncomplete_task, undelete_task, update_task |
| People API | get_user_profile, search_contacts, search_directory_people | — |

## Identity and relations

Qualify keys by account and service. Names, titles and mail subjects can collide. Preserve provider IDs after creation. Search results and page tokens are views and cursors. A calendar event describes a planned occurrence and a task resource is a list entry. Neither proves that the underlying activity took place.

| Resource | Identity | Attributes and links |
|---|---|---|
| Calendar | calendar ID | Summary, time zone and access role. Contains events |
| Event | calendar ID + event ID | Summary, organizer, attendees and responses, start/end (date or date-time), recurrence and status. An instance can refer to its recurring event |
| Task list | task-list ID | Title, updated time. Contains tasks |
| Task | list ID + task ID | Title, notes, due date, parent, position and status. Completion, deletion and restoration are distinct transitions |
| Gmail thread, message | thread ID, message ID | Thread groups messages. Message has sender, recipients, subject, body, attachments and label IDs |
| Draft, filter, label | draft ID, filter ID, label ID | Draft wraps an editable message. A filter associates criteria with actions. Labels classify messages |
| Shared drive, file | drive ID, file ID | File carries name, MIME type, parent folder, trash state and optional shared drive. A folder is a file of folder MIME type |
| Revision, permission | file ID + revision or permission ID | Version of file content, or a principal's role on the file |
| Document, spreadsheet, presentation | Drive file ID | Document contains structural elements. Spreadsheet contains sheets (sheetId) and cell ranges. Presentation contains pages and page elements identified by object ID |
| Chat space, message, membership | resource name within Chat | Space contains threads, messages and memberships. Message references sender and parent space. Read position and notification preference belong to a user in a space |
| Person | People resource name | Names, addresses and profile metadata. Contact and directory searches offer different views. Email and display name are attributes |

Copies create new file IDs. Trashing preserves a resource identity. Sending a message can disclose content outside the account. Reading shared data may itself require provider approval. The operation table describes provider capabilities; local role, target and consent are separate decisions.
