// Directory listings keyed by the same relative path used by the files API
// (`''` is the application root). Directories are loaded lazily, so a listed
// directory only has children after it has been expanded at least once.
function joinPath(parent, name) {
  return parent ? `${parent}/${name}` : name
}

// flattenTree turns the lazy `folders` cache plus the `expanded` flags into a
// pre-order list of renderable rows. A row is emitted for every entry returned
// by the API, including unavailable ones (they render disabled). Descendants of
// a collapsed directory are omitted, and depths start at 0 for root entries.
export function flattenTree(folders, expanded, root = '') {
  const rows = []
  const visited = new Set()

  function walk(path, depth) {
    if (visited.has(path)) return
    visited.add(path)
    const entries = folders?.[path]
    if (!Array.isArray(entries)) return
    for (const entry of entries) {
      if (!entry || typeof entry.name !== 'string') continue
      const fullPath = joinPath(path, entry.name)
      const directory = entry.directory === true
      const available = entry.available !== false
      rows.push({
        path: fullPath,
        name: entry.name,
        depth,
        directory,
        size: entry.size,
        modified: entry.modified,
        available,
      })
      if (directory && available && expanded?.[fullPath] === true) walk(fullPath, depth + 1)
    }
  }

  // The root listing is never collapsible, so it is always walked when loaded.
  walk(root, 0)
  return rows
}
