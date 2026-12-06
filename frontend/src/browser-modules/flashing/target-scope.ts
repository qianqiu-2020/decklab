type Scope = {actor?: string; key?: string; serial?: string; target_id?: string; target_generation?: string};

export function scope(selected: FlashBoard) {
  var value: Scope = {actor: 'web'};
  if (selected.target_id) {
    value.target_id = selected.target_id;
    value.target_generation = selected.target_generation || selected.generation;
    if (selected.serial) value.serial = selected.serial;
  } else { value.key = selected.key; value.serial = selected.serial; }
  return value;
}
export function query(selected: FlashBoard) {
  var value = scope(selected);
  delete value.actor;
  return Object.entries(value).map(function ([key, entry]) { return '&' + key + '=' + encodeURIComponent(String(entry)); }).join('');
}
export function taskQuery(selected: FlashBoard, limit: number) {
  return '/api/tasks?limit=' + limit + '&offset=0'
    + (selected.target_id ? '' : '&target_serial=' + encodeURIComponent(String(selected.serial))) + query(selected);
}
