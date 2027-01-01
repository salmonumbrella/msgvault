/** A made-up PMTiles v3 archive: one world tile holding one town, Exampleton, just north of Lisbon's pins. */
export function townArchive(): Buffer {
  const varint = (value: number): number[] => value < 128 ? [value] : [(value % 128) + 128, ...varint(Math.floor(value / 128))];
  // Protocol buffer fields, as the Mapbox Vector Tile format numbers them.
  const number = (field: number, value: number) => [...varint(field << 3), ...varint(value)];
  const bytes = (field: number, value: ArrayLike<number>) => [...varint((field << 3) | 2), ...varint(value.length), ...Array.from(value)];
  const text = (field: number, value: string) => bytes(field, Buffer.from(value));

  const properties: [string, string | number][] = [['kind', 'locality'], ['name', 'Exampleton'], ['min_zoom', 7], ['population_rank', 8]];
  // A point at (1944, 1565) of the tile's 4096 units: a MoveTo, then zigzag-encoded x and y.
  const town = [
    ...bytes(2, properties.flatMap((_, index) => [index, index])),
    ...number(3, 1),
    ...bytes(4, [9, ...varint(1944 * 2), ...varint(1565 * 2)]),
  ];
  const tile = bytes(3, [
    ...number(15, 2),
    ...text(1, 'places'),
    ...bytes(2, town),
    ...properties.flatMap(([key]) => text(3, key)),
    ...properties.flatMap(([, value]) => bytes(4, typeof value === 'string' ? text(1, value) : number(5, value))),
    ...number(5, 4096),
  ]);

  // The root directory's one entry: one tile, ID 0, a run of 1, its length, and offset 0 (written as 1).
  const directory = [1, 0, 1, ...varint(tile.length), 1];
  const metadata = Buffer.from('{}');
  const header = Buffer.alloc(127);
  header.write('PMTiles');
  header[7] = 3;
  const sections = [directory.length, metadata.length, 0, tile.length];
  let offset = header.length;
  // Offset and length of the directory, metadata, leaf directories and tiles.
  sections.forEach((length, index) => {
    header.writeBigUInt64LE(BigInt(offset), 8 + index * 16);
    header.writeBigUInt64LE(BigInt(length), 16 + index * 16);
    offset += length;
  });
  // One addressed tile, entry and content, clustered, nothing compressed, vector tiles, zoom 0 only.
  for (const at of [72, 80, 88]) header.writeBigUInt64LE(1n, at);
  header.set([1, 1, 1, 1, 0, 0], 96);
  [-180, -85, 180, 85].forEach((degrees, index) => header.writeInt32LE(degrees * 1e7, 102 + index * 4));
  return Buffer.concat([header, Buffer.from(directory), metadata, Buffer.from(tile)]);
}
