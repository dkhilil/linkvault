import { useCollections } from "@linkwarden/router/collections";
import { CollectionIncludingMembersAndLinkCount } from "@linkwarden/types/global";
import { ancestorIds, buildTree, Tree } from "@/lib/collectionTree";

type CollectionItem = { id: number; name: string; parentId: number | null };

const NO_COLLECTIONS: CollectionIncludingMembersAndLinkCount[] = [];

// One tree per fetched collection list, shared by every card on the page
// rather than built again for each.
const trees = new WeakMap<object, Tree<CollectionItem>>();

export function useCollectionTree() {
  const { data: collections = NO_COLLECTIONS } = useCollections();

  let tree = trees.get(collections);
  if (!tree) {
    tree = buildTree(
      collections.map((c) => ({
        id: c.id as number,
        name: c.name,
        parentId: c.parentId ?? null,
      }))
    );
    trees.set(collections, tree);
  }

  return tree;
}

// The collections `id` sits under, top level first.
export function useCollectionParents(id: number | undefined) {
  const tree = useCollectionTree();

  return id === undefined
    ? []
    : ancestorIds(tree, id).map((parentId) => tree.byId.get(parentId)!);
}
