// A README shares its file name with many files, so it is searched for with its directory.
function searchName(path) {
  const parts = path.split('/');
  return parts.slice(parts.at(-1) === 'README.md' ? -2 : -1).join('/');
}

export function findGoDocReferences(source, documents) {
  const references = [];

  for (const path of documents) {
    const name = searchName(path);
    let line = 1;
    let previousIndex = 0;
    let lastReportedLine = 0;
    for (let start = 0; start <= source.length;) {
      const index = source.indexOf(name, start);
      if (index === -1) break;
      line += source.slice(previousIndex, index).split('\n').length - 1;
      if (line !== lastReportedLine) {
        references.push({path, line});
        lastReportedLine = line;
      }
      previousIndex = index;
      start = index + 1;
    }
  }
  return references;
}
