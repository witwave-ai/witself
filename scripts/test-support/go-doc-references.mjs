// A README shares its file name with many files, so it is searched for with its directory.
function searchName(path) {
  const parts = path.split('/');
  return parts.slice(parts.at(-1) === 'README.md' ? -2 : -1).join('/');
}

export function findGoDocReferences(source, documents) {
  const lines = source.split('\n');
  const references = [];

  for (const path of documents) {
    const name = searchName(path);
    for (const [index, line] of lines.entries()) {
      if (line.includes(name)) {
        references.push({path, line: index + 1});
      }
    }
  }
  return references;
}
