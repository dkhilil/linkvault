import { removeFile } from "./removeFile";

const removeFiles = async (linkId: number, collectionId: number) => {
  // PDF
  await removeFile({
    filePath: `archives/${collectionId}/${linkId}.pdf`,
  });
  // Images
  await removeFile({
    filePath: `archives/${collectionId}/${linkId}.png`,
  });
  await removeFile({
    filePath: `archives/${collectionId}/${linkId}.jpeg`,
  });
  await removeFile({
    filePath: `archives/${collectionId}/${linkId}.jpg`,
  });
  // HTML
  await removeFile({
    filePath: `archives/${collectionId}/${linkId}.html`,
  });
  // Preview
  await removeFile({
    filePath: `archives/preview/${collectionId}/${linkId}.jpeg`,
  });
  // Readability
  await removeFile({
    filePath: `archives/${collectionId}/${linkId}_readability.json`,
  });
};

export { removeFiles };
