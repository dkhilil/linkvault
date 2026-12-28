import { useParams } from "react-router";
import {
  ComponentType,
  KeyboardEvent,
  ReactElement,
  useCallback,
  useEffect,
  useMemo,
  useRef,
  useState,
} from "react";
import { useTranslation } from "react-i18next";
import { styles } from "./styles";
import { Option } from "@linkwarden/types/inputSelect";
import CreatableSelect from "react-select/creatable";
import Select, {
  components,
  MenuListProps,
  OptionProps,
  SelectInstance,
  StylesConfig,
} from "react-select";
import { useCollections } from "@linkwarden/router/collections";
import clsx from "clsx";
import VirtualRows, { useVirtualRows } from "@/components/VirtualRows";
import {
  ancestorIds,
  buildTree,
  matchesSearch,
  searchOpenIds,
  TreeNode,
  visibleRows,
} from "@/lib/collectionTree";

// A collection in the list. The value picked can also be a collection being
// created, or the default passed in before the collections have loaded, which
// have only a label and maybe a value.
type CollectionOption = Option &
  Partial<
    TreeNode<{
      id: number;
      name: string;
      parentId: number | null;
      ownerId: number;
      count?: { links: number };
    }>
  >;

const DefaultMenuList = components.MenuList as ComponentType<
  MenuListProps<CollectionOption, false>
>;

// An option's height (one line) until rows are measured.
const ESTIMATED_OPTION_HEIGHT = 37;

// Indent per tree level, in rem.
const INDENT = 1.25;

// Renders only the options near the visible part of the menu, since it can
// list thousands of collections.
function VirtualMenuList(props: MenuListProps<CollectionOption, false>) {
  // react-select's own option elements, passed through untouched so a row that
  // stays mounted isn't rendered again (Children.toArray would clone them).
  const options = (
    Array.isArray(props.children) ? props.children : [props.children]
  ) as ReactElement[];

  const rows = useVirtualRows({
    count: options.length,
    getItemKey: (index) => options[index]?.key ?? index,
    estimateSize: () => ESTIMATED_OPTION_HEIGHT,
  });

  const renderRow = useCallback(
    (index: number) => (
      // Each option sits alone in its row, so it can't tell it's the last one
      // from :last-child.
      <div
        className={index === options.length - 1 ? "[&>*]:border-0" : undefined}
      >
        {options[index]}
      </div>
    ),
    [options]
  );

  // react-select scrolls to the highlighted option only while it's mounted, so
  // the virtual list brings it in: the chosen collection when the menu opens
  // deep in the list, or the next one on arrow keys.
  const focusedIndex = options.findIndex(
    (option) => (option.props as OptionProps).isFocused
  );
  const { virtualizer } = rows;

  useEffect(() => {
    if (focusedIndex >= 0) virtualizer.scrollToIndex(focusedIndex);
  }, [focusedIndex, virtualizer]);

  return (
    <DefaultMenuList {...props}>
      <VirtualRows rows={rows} renderRow={renderRow} />
    </DefaultMenuList>
  );
}

type Props = {
  onChange: any;
  showDefaultValue?: boolean;
  defaultValue?:
    | {
        label: string;
        value?: number;
      }
    | undefined;
  creatable?: boolean;
  autoFocus?: boolean;
  onBlur?: any;
  className?: string;
  // Adds a first choice with this label and no collection, e.g. "All
  // collections"; it stays listed while searching.
  allLabel?: string;
  // Makes the choice follow the caller: null is the allLabel choice, a
  // collection not in the list shows with the label given.
  value?: { label: string; value?: number } | null;
  isDisabled?: boolean;
  ariaLabel?: string;
};

export default function CollectionSelection({
  onChange,
  defaultValue,
  showDefaultValue = true,
  creatable = true,
  autoFocus,
  onBlur,
  className,
  allLabel,
  value: controlledValue,
  isDisabled,
  ariaLabel,
}: Props) {
  const { t } = useTranslation();
  const { data: collections = [] } = useCollections();

  const { id } = useParams();

  const collectionId = Number(id);
  const controlled = controlledValue !== undefined;

  // The route's collection is a default only for an uncontrolled picker: on
  // other pages the id in the route isn't a collection's.
  const activeCollection = controlled
    ? undefined
    : collections.find((e) => {
        return e.id === collectionId;
      });

  if (activeCollection && !defaultValue) {
    defaultValue = {
      value: activeCollection?.id,
      label: activeCollection?.name,
    };
  }

  // Built once per change to the collections: react-select keeps the
  // highlighted option by identity, so options rebuilt on every render would
  // send the highlight back to the top whenever a branch opens or closes.
  const tree = useMemo(
    () =>
      buildTree(
        collections.map((e) => ({
          id: e.id as number,
          name: e.name,
          parentId: e.parentId ?? null,
          value: e.id as number,
          label: e.name,
          ownerId: e.ownerId,
          count: e._count,
        }))
      ),
    [collections]
  );

  const [selected, setSelected] = useState<CollectionOption | null>(
    showDefaultValue ? defaultValue ?? null : null
  );
  const [expanded, setExpanded] = useState<ReadonlySet<number>>(new Set());
  const [search, setSearch] = useState("");
  const searching = search.trim() !== "";

  const allOption = useMemo<CollectionOption | null>(
    () => (allLabel !== undefined ? { label: allLabel } : null),
    [allLabel]
  );

  const current = controlled ? controlledValue : selected;
  const selectedId =
    typeof current?.value === "number" ? current.value : undefined;

  // The value as the list's own option, which is how react-select finds it to
  // highlight it when the menu opens.
  const value =
    (selectedId !== undefined && tree.byId.get(selectedId)) ||
    (current === null || (current.value === undefined && allOption)
      ? allOption
      : current);

  // The chosen collection's branch opens on its own, so the list shows where
  // it sits.
  useEffect(() => {
    if (selectedId === undefined) return;

    const ids = ancestorIds(tree, selectedId);
    setExpanded((open) =>
      ids.every((id) => open.has(id)) ? open : new Set([...open, ...ids])
    );
  }, [tree, selectedId]);

  const rows = useMemo(
    () => visibleRows(tree, expanded, search),
    [tree, expanded, search]
  );

  const options = useMemo<CollectionOption[]>(
    () => (allOption ? [allOption, ...rows] : rows),
    [allOption, rows]
  );

  const searchOpen = useMemo(
    () => (searching ? searchOpenIds(rows) : null),
    [searching, rows]
  );

  const toggle = (id: number) =>
    setExpanded((open) => {
      const next = new Set(open);
      if (!next.delete(id)) next.add(id);
      return next;
    });

  const selectRef = useRef<SelectInstance<CollectionOption, false>>(null);

  // Right opens the highlighted collection's branch and left closes it. While
  // searching they move the cursor in the search text instead.
  const handleKeyDown = (e: KeyboardEvent<HTMLDivElement>) => {
    if (searching || (e.key !== "ArrowLeft" && e.key !== "ArrowRight")) return;

    const select = selectRef.current;
    const focused = select?.props.menuIsOpen
      ? select.state.focusedOption
      : null;
    if (!focused?.hasChildren || focused.id === undefined) return;

    if (expanded.has(focused.id) === (e.key === "ArrowRight")) return;

    e.preventDefault();
    toggle(focused.id);
  };

  const handleChange = (option: CollectionOption | null) => {
    setSelected(option);
    onChange(option);
  };

  const customOption = ({
    data,
    innerProps,
    isFocused,
    isSelected,
  }: OptionProps<CollectionOption, false>) => {
    const open =
      data.id !== undefined &&
      (searchOpen ? searchOpen.has(data.id) : expanded.has(data.id));

    return (
      <div
        {...innerProps}
        className={clsx(
          "flex items-center gap-1 py-2 pr-2 border-b border-neutral-content hover:bg-neutral-content duration-100 cursor-pointer",
          isFocused && "bg-neutral-content",
          isSelected && "font-semibold"
        )}
        style={{ paddingLeft: `${0.25 + (data.depth ?? 0) * INDENT}rem` }}
      >
        {data.hasChildren ? (
          <button
            type="button"
            tabIndex={-1}
            disabled={searching}
            aria-expanded={open}
            aria-label={t(open ? "hide_subcollections" : "show_subcollections")}
            onClick={(e) => {
              // Opening a branch isn't choosing the collection.
              e.stopPropagation();
              if (data.id !== undefined) toggle(data.id);
            }}
            className="flex h-6 w-6 shrink-0 items-center justify-center rounded opacity-60 hover:opacity-100"
          >
            <i
              className={clsx(
                "bi-caret-right-fill text-xs duration-100",
                open && "rotate-90"
              )}
            />
          </button>
        ) : (
          <span className="w-6 shrink-0" />
        )}
        <span
          className={clsx(
            "grow truncate",
            // Parents shown only to place a match.
            searching &&
              data !== allOption &&
              !matchesSearch(data.label, search) &&
              "text-neutral"
          )}
        >
          {data.label}
        </span>
        <span className="text-sm text-neutral">{data.count?.links}</span>
      </div>
    );
  };

  const shared = {
    ref: selectRef,
    isClearable: false,
    className: clsx("react-select-container", className),
    classNamePrefix: "react-select",
    onChange: handleChange,
    options,
    // The list filters itself, keeping each match's parents.
    filterOption: null,
    inputValue: search,
    onInputChange: setSearch,
    onKeyDown: handleKeyDown,
    value,
    styles: styles as StylesConfig<CollectionOption, false>,
    autoFocus,
    onBlur,
    isDisabled,
    "aria-label": ariaLabel,
    components: {
      Option: customOption,
      MenuList: VirtualMenuList,
    },
  };

  return creatable ? <CreatableSelect {...shared} /> : <Select {...shared} />;
}
