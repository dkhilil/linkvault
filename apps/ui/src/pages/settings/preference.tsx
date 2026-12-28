import { useState, useEffect } from "react";
import { toast } from "react-hot-toast";
import Checkbox from "@/components/Checkbox";
import useLocalSettingsStore from "@/store/localSettings";
import { useTranslation } from "react-i18next";
import { TagSort } from "@linkwarden/types/global";
import {
  useUpdateUser,
  useUpdateUserPreference,
  useUser,
} from "@linkwarden/router/user";
import { useConfig } from "@linkwarden/router/config";
import { useTags, useUpsertTags } from "@linkwarden/router/tags";
import TagSelection from "@/components/InputSelect/TagSelection";
import { useArchivalTags } from "@/hooks/useArchivalTags";
import { isArchivalTag } from "@linkwarden/lib/isArchivalTag";
import { resolveTheme } from "@linkwarden/lib/utils";
import { Button } from "@/components/ui/button";
import {
  Tooltip,
  TooltipContent,
  TooltipProvider,
  TooltipTrigger,
} from "@/components/ui/tooltip";
import { Separator } from "@/components/ui/separator";

export default function Page() {
  const { t } = useTranslation();
  const { settings, updateSettings } = useLocalSettingsStore();
  const updateUserPreference = useUpdateUserPreference();
  const { data: account } = useUser() as any;
  const { data: tags } = useTags({
    sort: TagSort.NameAZ,
  });
  const upsertTags = useUpsertTags();
  const {
    ARCHIVAL_OPTIONS,
    archivalTags,
    options,
    addTags,
    toggleOption,
    removeTag,
  } = useArchivalTags(tags ? tags : []);
  const updateUser = useUpdateUser();
  const [archiveSubmitLoader, setArchiveSubmitLoader] = useState(false);
  const [linkSubmitLoader, setLinkSubmitLoader] = useState(false);
  const [chatSubmitLoader, setChatSubmitLoader] = useState(false);

  const [preventDuplicateLinks, setPreventDuplicateLinks] = useState<boolean>(
    account.preventDuplicateLinks || false
  );
  const [archiveAsScreenshot, setArchiveAsScreenshot] = useState<boolean>(
    account.archiveAsScreenshot || false
  );
  const [archiveAsMonolith, setArchiveAsMonolith] = useState<boolean>(
    account.archiveAsMonolith || false
  );
  const [archiveAsPDF, setArchiveAsPDF] = useState<boolean>(
    account.archiveAsPDF || false
  );
  const [archiveAsReadable, setArchiveAsReadable] = useState<boolean>(false);
  const [archiveAsWaybackMachine, setArchiveAsWaybackMachine] =
    useState<boolean>(account.archiveAsWaybackMachine || false);
  const [hideCookieBannersAndAds, setHideCookieBannersAndAds] =
    useState<boolean>(account.hideCookieBannersAndAds ?? true);
  const [linksRouteTo, setLinksRouteTo] = useState(account.linksRouteTo);
  const [chatRecall, setChatRecall] = useState<boolean>(
    account.chatRecall ?? true
  );
  const [hasArchiveTagChanges, setHasArchiveTagChanges] = useState(false);
  const { data: config } = useConfig();

  function objectIsEmpty(obj: object) {
    return Object.keys(obj).length === 0;
  }

  useEffect(() => {
    if (!objectIsEmpty(account)) {
      setArchiveAsScreenshot(account.archiveAsScreenshot ?? false);
      setArchiveAsMonolith(account.archiveAsMonolith ?? false);
      setArchiveAsPDF(account.archiveAsPDF ?? false);
      setArchiveAsReadable(account.archiveAsReadable ?? false);
      setArchiveAsWaybackMachine(account.archiveAsWaybackMachine ?? false);
      setHideCookieBannersAndAds(account.hideCookieBannersAndAds ?? true);
      setLinksRouteTo(account.linksRouteTo);
      setPreventDuplicateLinks(account.preventDuplicateLinks ?? false);
      setChatRecall(account.chatRecall ?? true);
    }
  }, [account]);

  useEffect(() => {
    if (!tags || !archivalTags) return;

    const hasChanges = archivalTags.some((newTag) => {
      const originalTag = tags.find((t) => t.name === newTag.label);

      if (!originalTag) return true;

      return (
        newTag.archiveAsScreenshot !== originalTag.archiveAsScreenshot ||
        newTag.archiveAsMonolith !== originalTag.archiveAsMonolith ||
        newTag.archiveAsPDF !== originalTag.archiveAsPDF ||
        newTag.archiveAsReadable !== originalTag.archiveAsReadable ||
        newTag.archiveAsWaybackMachine !== originalTag.archiveAsWaybackMachine
      );
    });

    setHasArchiveTagChanges(hasChanges);
  }, [archivalTags, tags]);

  const baseUserPayload = () => ({
    id: account?.id,
    username: account?.username,
    email: account?.email,
  });

  const hasArchivePreferenceChanges =
    !!account?.id &&
    (archiveAsScreenshot !== (account.archiveAsScreenshot ?? false) ||
      archiveAsMonolith !== (account.archiveAsMonolith ?? false) ||
      archiveAsPDF !== (account.archiveAsPDF ?? false) ||
      archiveAsReadable !== (account.archiveAsReadable ?? false) ||
      archiveAsWaybackMachine !== (account.archiveAsWaybackMachine ?? false) ||
      hideCookieBannersAndAds !== (account.hideCookieBannersAndAds ?? true));

  const hasArchiveChanges = hasArchivePreferenceChanges || hasArchiveTagChanges;

  const hasLinkChanges =
    !!account?.id &&
    (preventDuplicateLinks !== (account.preventDuplicateLinks ?? false) ||
      linksRouteTo !== account.linksRouteTo);

  const hasChatChanges =
    !!account?.id && chatRecall !== (account.chatRecall ?? true);

  const saveArchiveSection = async () => {
    if (!account?.id || !hasArchiveChanges) return;

    setArchiveSubmitLoader(true);
    const load = toast.loading(t("applying_settings"));

    try {
      const promises = [];

      if (hasArchivePreferenceChanges) {
        promises.push(
          updateUser.mutateAsync({
            ...baseUserPayload(),
            archiveAsScreenshot,
            archiveAsMonolith,
            archiveAsPDF,
            archiveAsReadable,
            archiveAsWaybackMachine,
            hideCookieBannersAndAds,
          })
        );
      }

      if (hasArchiveTagChanges) {
        promises.push(upsertTags.mutateAsync(archivalTags));
      }

      if (promises.length > 0) {
        await Promise.all(promises);
      }

      toast.success(t("settings_applied"));
    } catch (error: any) {
      toast.error(error.message);
    } finally {
      setArchiveSubmitLoader(false);
      toast.dismiss(load);
    }
  };

  const saveLinkSection = async () => {
    if (!account?.id || !hasLinkChanges) return;

    setLinkSubmitLoader(true);
    const load = toast.loading(t("applying_settings"));

    try {
      await updateUser.mutateAsync({
        ...baseUserPayload(),
        preventDuplicateLinks,
        linksRouteTo,
      });

      toast.success(t("settings_applied"));
    } catch (error: any) {
      toast.error(error.message);
    } finally {
      setLinkSubmitLoader(false);
      toast.dismiss(load);
    }
  };

  const saveChatSection = async () => {
    if (!account?.id || !hasChatChanges) return;

    setChatSubmitLoader(true);
    const load = toast.loading(t("applying_settings"));

    try {
      await updateUser.mutateAsync({ ...baseUserPayload(), chatRecall });

      toast.success(t("settings_applied"));
    } catch (error) {
      toast.error(error instanceof Error ? error.message : String(error));
    } finally {
      setChatSubmitLoader(false);
      toast.dismiss(load);
    }
  };

  return (
    <>
      <div className="flex items-center gap-2">
        <i className="bi-palette text-primary text-2xl"></i>
        <p className="capitalize text-3xl font-semibold tracking-tight inline">
          {t("preferences")}
        </p>
      </div>

      <Separator className="my-3" />

      <div className="flex flex-col gap-5">
        <div className="max-w-screen-sm w-full mx-auto">
          <div className="flex gap-3 w-full">
            {[
              {
                theme: "auto",
                label: t("system"),
                icon: "bi-circle-half",
                bgColor: "bg-[linear-gradient(110deg,#000_50%,#fff_50%)]",
                textColor: "text-white mix-blend-difference",
                activeColor: "text-white mix-blend-difference",
              },
              {
                theme: "dark",
                label: t("dark"),
                icon: "bi-moon-fill",
                bgColor: "bg-black",
                textColor: "text-white",
                activeColor: "text-primary",
              },
              {
                theme: "light",
                label: t("light"),
                icon: "bi-sun-fill",
                bgColor: "bg-white",
                textColor: "text-black",
                activeColor: "text-primary",
              },
            ].map(({ theme, label, icon, bgColor, textColor, activeColor }) => (
              <div
                key={theme}
                className={`w-full text-center outline-solid outline-neutral-content outline h-20 duration-100 rounded-lg flex items-center justify-center cursor-pointer select-none ${bgColor} ${
                  account.theme === theme ? "outline-primary" : ""
                }`}
                onClick={() => {
                  updateUserPreference.mutate({ theme: theme as any });
                  document.documentElement.setAttribute(
                    "data-theme",
                    resolveTheme(theme) || theme
                  );
                }}
              >
                <span
                  className={`flex items-center ${
                    account.theme === theme ? activeColor : textColor
                  }`}
                >
                  <i className={`${icon} sm:text-3xl text-lg`}></i>
                  <p className="ml-2 sm:text-xl text-lg">{label}</p>
                </span>
              </div>
            ))}
          </div>

          <div className="mt-3">
            <div className="flex gap-3 mx-auto">
              {[
                "--default",
                "--red",
                "--rose",
                "--yellow",
                "--green",
                "--orange",
                "--zinc",
              ].map((color) => (
                <div
                  key={color}
                  className="relative rounded-lg h-10 w-20 cursor-pointer"
                  style={{ backgroundColor: `oklch(var(${color}))` }}
                  onClick={() => updateSettings({ color })}
                >
                  {settings.color === color && (
                    <i className="bi-check2 text-xl text-base-100 absolute top-1/2 left-1/2 transform -translate-x-1/2 -translate-y-1/2"></i>
                  )}
                </div>
              ))}
            </div>
          </div>
        </div>

        <div>
          <div className="flex items-center gap-2">
            <i className="bi-archive text-primary text-2xl"></i>
            <p className="capitalize text-3xl font-semibold tracking-tight inline">
              {t("archive_settings")}
            </p>
          </div>

          <Separator className="my-3" />

          <p>{t("formats_to_archive")}</p>
          <div className="p-3">
            <Checkbox
              label={t("screenshot")}
              state={archiveAsScreenshot}
              onClick={() => setArchiveAsScreenshot(!archiveAsScreenshot)}
            />

            <Checkbox
              label={t("webpage")}
              state={archiveAsMonolith}
              onClick={() => setArchiveAsMonolith(!archiveAsMonolith)}
            />

            <Checkbox
              label={t("pdf")}
              state={archiveAsPDF}
              onClick={() => setArchiveAsPDF(!archiveAsPDF)}
            />

            <Checkbox
              label={t("readable")}
              state={archiveAsReadable}
              onClick={() => setArchiveAsReadable(!archiveAsReadable)}
            />

            <Checkbox
              label={t("archive_org_snapshot")}
              state={archiveAsWaybackMachine}
              onClick={() =>
                setArchiveAsWaybackMachine(!archiveAsWaybackMachine)
              }
            />
          </div>
          <div className="max-w-full">
            <p>{t("tag_preservation_rule_label")}</p>
          </div>
          <div className="p-3 max-w-screen-sm">
            <TagSelection
              isArchivalSelection
              onChange={addTags}
              options={options}
            />
            <div className="flex flex-col gap-2">
              {archivalTags &&
                archivalTags.filter(isArchivalTag).map((tag) => (
                  <div
                    key={tag.label}
                    className="w-full bg-base-200 py-2 px-4 rounded-md first-of-type:mt-4 max-w-full shadow"
                  >
                    <div className="flex justify-between gap-1">
                      <span className="block sm:text-lg truncate max-w-sm">
                        {tag.label}
                      </span>
                      <Button
                        variant="ghost"
                        size="icon"
                        onClick={() => removeTag(tag)}
                        className="hover:text-error"
                      >
                        <i className="bi-x text-lg leading-none"></i>
                      </Button>
                    </div>
                    <div className="flex flex-wrap items-center justify-between gap-1 mt-1">
                      <p className="text-sm">{t("preservation_rules")}</p>
                      <div className="flex gap-1">
                        {ARCHIVAL_OPTIONS.map(({ type, icon, label }) => (
                          <TooltipProvider key={type}>
                            <Tooltip>
                              <TooltipTrigger>
                                <Button
                                  variant="ghost"
                                  size="icon"
                                  onClick={() => toggleOption(tag, type)}
                                  className={
                                    tag[type]
                                      ? "bg-primary hover:bg-primary text-primary-foreground hover:text-primary-foreground"
                                      : ""
                                  }
                                >
                                  <i
                                    className={`${icon} text-lg leading-none`}
                                  ></i>
                                </Button>
                              </TooltipTrigger>
                              <TooltipContent>
                                <p>{label}</p>
                              </TooltipContent>
                            </Tooltip>
                          </TooltipProvider>
                        ))}
                      </div>
                    </div>
                  </div>
                ))}
            </div>
          </div>
          <div className="mb-3">
            <Checkbox
              label={t("hide_cookies_and_ads")}
              state={hideCookieBannersAndAds}
              onClick={() =>
                setHideCookieBannersAndAds(!hideCookieBannersAndAds)
              }
            />
            <p className="text-neutral text-sm">
              {t("hide_cookies_and_ads_desc")}
            </p>
          </div>
          <Button
            onClick={saveArchiveSection}
            disabled={archiveSubmitLoader || !hasArchiveChanges}
            className="mt-2 w-full sm:w-fit"
            variant="primary"
          >
            {t("save_changes")}
          </Button>
        </div>

        <div>
          <div className="flex items-center gap-2">
            <i className="bi-link-45deg text-primary text-2xl"></i>
            <p className="capitalize text-3xl font-semibold tracking-tight inline">
              {t("link_settings")}
            </p>
          </div>

          <Separator className="my-3" />

          <div className="mb-3">
            <Checkbox
              label={t("prevent_duplicate_links")}
              state={preventDuplicateLinks}
              onClick={() => setPreventDuplicateLinks(!preventDuplicateLinks)}
            />
          </div>
          <p>{t("clicking_on_links_should")}</p>
          <div className="p-3">
            <label
              className="label cursor-pointer flex gap-2 justify-start w-fit"
              tabIndex={0}
              role="button"
            >
              <input
                type="radio"
                name="link-preference-radio"
                className="radio checked:bg-primary"
                value="Original"
                checked={linksRouteTo === "ORIGINAL"}
                onChange={() => setLinksRouteTo("ORIGINAL")}
              />
              <span className="label-text">{t("open_original_content")}</span>
            </label>

            <label
              className="label cursor-pointer flex gap-2 justify-start w-fit"
              tabIndex={0}
              role="button"
            >
              <input
                type="radio"
                name="link-preference-radio"
                className="radio checked:bg-primary"
                value="Details"
                checked={linksRouteTo === "DETAILS"}
                onChange={() => setLinksRouteTo("DETAILS")}
              />
              <span className="label-text">{t("show_link_details")}</span>
            </label>

            <label
              className="label cursor-pointer flex gap-2 justify-start w-fit"
              tabIndex={0}
              role="button"
            >
              <input
                type="radio"
                name="link-preference-radio"
                className="radio checked:bg-primary"
                value="PDF"
                checked={linksRouteTo === "PDF"}
                onChange={() => setLinksRouteTo("PDF")}
              />
              <span className="label-text">{t("open_pdf_if_available")}</span>
            </label>

            <label
              className="label cursor-pointer flex gap-2 justify-start w-fit"
              tabIndex={0}
              role="button"
            >
              <input
                type="radio"
                name="link-preference-radio"
                className="radio checked:bg-primary"
                value="Readable"
                checked={linksRouteTo === "READABLE"}
                onChange={() => setLinksRouteTo("READABLE")}
              />
              <span className="label-text">
                {t("open_readable_if_available")}
              </span>
            </label>

            <label
              className="label cursor-pointer flex gap-2 justify-start w-fit"
              tabIndex={0}
              role="button"
            >
              <input
                type="radio"
                name="link-preference-radio"
                className="radio checked:bg-primary"
                value="Monolith"
                checked={linksRouteTo === "MONOLITH"}
                onChange={() => setLinksRouteTo("MONOLITH")}
              />
              <span className="label-text">
                {t("open_webpage_if_available")}
              </span>
            </label>

            <label
              className="label cursor-pointer flex gap-2 justify-start w-fit"
              tabIndex={0}
              role="button"
            >
              <input
                type="radio"
                name="link-preference-radio"
                className="radio checked:bg-primary"
                value="Screenshot"
                checked={linksRouteTo === "SCREENSHOT"}
                onChange={() => setLinksRouteTo("SCREENSHOT")}
              />
              <span className="label-text">
                {t("open_screenshot_if_available")}
              </span>
            </label>
          </div>
          <Button
            onClick={saveLinkSection}
            disabled={linkSubmitLoader || !hasLinkChanges}
            className="mt-2 w-full sm:w-fit"
            variant="primary"
          >
            {t("save_changes")}
          </Button>
        </div>

        {config?.CHAT && (
          <div>
            <div className="flex items-center gap-2">
              <i className="bi-chat-dots text-primary text-2xl"></i>
              <p className="capitalize text-3xl font-semibold tracking-tight inline">
                {t("chat_settings")}
              </p>
            </div>

            <Separator className="my-3" />

            <div className="mb-3">
              <Checkbox
                label={t("chat_recall")}
                state={chatRecall}
                onClick={() => setChatRecall(!chatRecall)}
              />
              <p className="text-neutral text-sm">{t("chat_recall_desc")}</p>
            </div>
            <Button
              onClick={saveChatSection}
              disabled={chatSubmitLoader || !hasChatChanges}
              className="mt-2 w-full sm:w-fit"
              variant="primary"
            >
              {t("save_changes")}
            </Button>
          </div>
        )}

        {config?.POSTHOG_KEY && (
          <div>
            <div className="flex items-center gap-2">
              <i className="bi-shield-check text-primary text-2xl"></i>
              <p className="capitalize text-3xl font-semibold tracking-tight inline">
                {t("privacy")}
              </p>
            </div>

            <Separator className="my-3" />

            <Checkbox
              label={t("share_usage_analytics")}
              state={account.shareUsageAnalytics ?? true}
              disabled={updateUserPreference.isPending}
              onClick={() =>
                updateUserPreference.mutate(
                  // Matches the checkbox, which shows on while the account
                  // is still loading
                  {
                    shareUsageAnalytics: !(account.shareUsageAnalytics ?? true),
                  },
                  {
                    onSuccess: () => toast.success(t("settings_applied")),
                    onError: (error) => toast.error(error.message),
                  }
                )
              }
            />
            <p className="text-neutral text-sm">
              {t("share_usage_analytics_desc")}
            </p>
          </div>
        )}
      </div>
    </>
  );
}
