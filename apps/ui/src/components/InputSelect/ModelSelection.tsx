import { ComponentType, useId, useMemo, useState } from "react";
import { useTranslation } from "react-i18next";
import { TFunction } from "i18next";
import Select, {
  components,
  MenuListProps,
  OptionProps,
  SingleValueProps,
  StylesConfig,
} from "react-select";
import clsx from "clsx";
import toast from "react-hot-toast";
import {
  ChatModel,
  ChatModelPicker,
  useUpdateChatModel,
} from "@linkwarden/router/chat";
import { styles } from "./styles";
import Checkbox from "@/components/Checkbox";
import TextInput from "@/components/TextInput";
import { Button } from "@/components/ui/button";
import {
  filterModels,
  formatContext,
  formatPrice,
  ModelFilters,
  modelTags,
} from "@/lib/chatModels";

// The grey line under a model's id: its prices per million tokens, context
// size and tags.
function modelDetails(t: TFunction, model: ChatModel) {
  return [
    model.outputPrice !== null &&
      t("model_output_price", { price: formatPrice(model.outputPrice) }),
    model.inputPrice !== null &&
      t("model_input_price", { price: formatPrice(model.inputPrice) }),
    model.context > 0 &&
      t("model_context", { size: formatContext(model.context) }),
    modelTags(model).join(", "),
  ]
    .filter(Boolean)
    .join(" · ");
}

function ModelOption({
  data,
  innerProps,
  isFocused,
  isSelected,
}: OptionProps<ChatModel, false>) {
  const { t } = useTranslation();
  const details = modelDetails(t, data);

  // react-select 5.7 leaves the option's role to the custom option.
  return (
    <div
      {...innerProps}
      role="option"
      aria-selected={isSelected}
      className={clsx(
        "px-3 py-2 border-b border-neutral-content last:border-0 cursor-pointer duration-100 hover:bg-neutral-content",
        isFocused && "bg-neutral-content"
      )}
    >
      <p
        className={clsx(
          "font-mono text-sm truncate",
          isSelected && "font-bold"
        )}
      >
        {data.id}
      </p>
      <p className="text-xs text-neutral truncate" title={details}>
        {details}
      </p>
    </div>
  );
}

const DefaultMenuList = components.MenuList as ComponentType<
  MenuListProps<ChatModel, false>
>;

function ListboxMenuList(props: MenuListProps<ChatModel, false>) {
  return (
    <DefaultMenuList
      {...props}
      innerProps={{
        ...props.innerProps,
        role: "listbox",
        "aria-label": props.selectProps["aria-label"],
      }}
    />
  );
}

const DefaultSingleValue = components.SingleValue as ComponentType<
  SingleValueProps<ChatModel, false>
>;

function ModelSingleValue(props: SingleValueProps<ChatModel, false>) {
  return (
    <DefaultSingleValue {...props}>
      <span className="font-mono text-sm">{props.data.id}</span>
    </DefaultSingleValue>
  );
}

type Props = {
  kind: "chat" | "rerank";
  title: string;
  description: string;
  picker: ChatModelPicker;
};

// A searchable list of DeepInfra's models with preset filters, choosing the
// chat's answering or reranking model for the whole server.
export default function ModelSelection({
  kind,
  title,
  description,
  picker,
}: Props) {
  const { t } = useTranslation();
  const titleId = useId();
  const priceId = useId();
  const updateModel = useUpdateChatModel();

  // A reranker only has to be a reranker, so its list starts unfiltered.
  const [filters, setFilters] = useState<Omit<ModelFilters, "maxPrice">>({
    compatible: kind === "chat",
    reasoning: false,
    priceLimit: false,
  });
  // Kept as typed, so "1." or an emptied field don't jump back.
  const [maxPrice, setMaxPrice] = useState("1.00");

  const options = useMemo(
    () =>
      filterModels(picker.models, {
        ...filters,
        maxPrice: Number(maxPrice),
      }),
    [picker.models, filters, maxPrice]
  );

  const inUse = picker.selected ?? picker.default;
  const listedModel = picker.models.find((model) => model.id === inUse);
  // A model the list doesn't have (any more) shows by its id alone.
  const inUseModel: ChatModel | null =
    inUse === null
      ? null
      : listedModel ?? {
          id: inUse,
          inputPrice: null,
          outputPrice: null,
          context: 0,
          tags: [],
          compatible: true,
        };

  const choose = (model: string | null) => {
    updateModel.mutate(
      { kind, model },
      {
        onSuccess: () =>
          toast.success(t(model === null ? "model_reset" : "model_saved")),
        onError: (error) => toast.error(error.message),
      }
    );
  };

  return (
    <section aria-labelledby={titleId} className="mb-8">
      <p
        id={titleId}
        className="capitalize text-2xl font-semibold tracking-tight"
      >
        {title}
      </p>
      <p className="text-neutral mb-3">{description}</p>

      <div className="flex flex-wrap items-center gap-x-5 gap-y-1 mb-2">
        <Checkbox
          label={t("works_with_linkvault")}
          state={filters.compatible}
          onClick={() =>
            setFilters((f) => ({ ...f, compatible: !f.compatible }))
          }
        />
        {kind === "chat" && (
          <Checkbox
            label={t("reasoning")}
            state={filters.reasoning}
            onClick={() =>
              setFilters((f) => ({ ...f, reasoning: !f.reasoning }))
            }
          />
        )}
        <div className="flex items-center gap-2">
          <Checkbox
            label={t(kind === "chat" ? "output_at_most" : "input_at_most")}
            state={filters.priceLimit}
            onClick={() =>
              setFilters((f) => ({ ...f, priceLimit: !f.priceLimit }))
            }
          />
          <label htmlFor={priceId} className="sr-only">
            {t("max_price_per_million")}
          </label>
          <span className="flex items-center gap-1">
            $
            <TextInput
              id={priceId}
              type="number"
              min={0}
              step={0.01}
              inputMode="decimal"
              value={maxPrice}
              onChange={(e) => {
                setMaxPrice(e.target.value);
                // Setting a limit means using it.
                setFilters((f) => ({ ...f, priceLimit: true }));
              }}
              className="w-20 py-1"
            />
            <span className="text-sm">{t("per_million_tokens")}</span>
          </span>
        </div>
      </div>

      <Select
        aria-label={title}
        className="react-select-container"
        classNamePrefix="react-select"
        styles={styles as StylesConfig<ChatModel, false>}
        options={options}
        value={inUseModel}
        getOptionLabel={(model: ChatModel) => model.id}
        getOptionValue={(model: ChatModel) => model.id}
        // Ids only: the tags would match far more than what was typed.
        filterOption={(option: { value: string }, input: string) =>
          option.value.toLowerCase().includes(input.trim().toLowerCase())
        }
        onChange={(model: ChatModel | null) => {
          if (model && model.id !== picker.selected) choose(model.id);
        }}
        isDisabled={updateModel.isPending}
        placeholder={t("search_models")}
        noOptionsMessage={() => t("no_models_match")}
        maxMenuHeight={360}
        components={{
          Option: ModelOption,
          MenuList: ListboxMenuList,
          SingleValue: ModelSingleValue,
        }}
      />

      <div className="mt-3 text-sm" data-testid={`${kind}-model-in-use`}>
        <p>
          {t("model_in_use")}{" "}
          <span className="font-mono">{inUse ?? t("reranking_off")}</span>{" "}
          <span className="text-neutral">
            (
            {picker.selected === null
              ? t("model_server_default")
              : t("model_chosen")}
            )
          </span>
        </p>
        {inUseModel && (
          <p className="text-neutral">
            {listedModel ? modelDetails(t, listedModel) : t("model_not_listed")}
          </p>
        )}
        {picker.selected !== null && (
          <Button
            variant="outline"
            size="sm"
            className="mt-2"
            disabled={updateModel.isPending}
            onClick={() => choose(null)}
          >
            {picker.default === null
              ? t("reset_to_reranking_off")
              : t("reset_to_default_model", { model: picker.default })}
          </Button>
        )}
      </div>
    </section>
  );
}
