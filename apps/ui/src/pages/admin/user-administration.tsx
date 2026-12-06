import NewUserModal from "@/components/ModalContent/NewUserModal";
import type { User } from "@linkwarden/prisma/client";
import { useEffect, useState } from "react";
import { useTranslation } from "react-i18next";
import UserListing from "@/components/UserListing";
import { useUsers } from "@linkwarden/router/users";
import { Button } from "@/components/ui/button";
import { Separator } from "@/components/ui/separator";
import { useConfig } from "@linkwarden/router/config";
import { useNavigate } from "react-router";
import { useUser } from "@linkwarden/router/user";

type UserModal = {
  isOpen: boolean;
  userId: number | null;
};

export default function Page() {
  const { t } = useTranslation();

  const { data: users = [] } = useUsers();

  const { data: user } = useUser();
  const { data: config } = useConfig();
  const navigate = useNavigate();

  useEffect(() => {
    // user starts as an empty placeholder; only redirect once it has loaded
    if (config && user?.id && user.id !== (config.ADMIN || 1)) {
      navigate("/dashboard", { replace: true });
    }
  }, [config, user]);

  const [searchQuery, setSearchQuery] = useState("");
  const [filteredUsers, setFilteredUsers] = useState<User[] | null>(null);

  const [deleteUserModal, setDeleteUserModal] = useState<UserModal>({
    isOpen: false,
    userId: null,
  });

  const [newUserModal, setNewUserModal] = useState(false);

  const handleSearch = (query: string) => {
    setSearchQuery(query);

    if (users) {
      const filtered = users.filter((user: any) =>
        JSON.stringify(user).toLowerCase().includes(query.toLowerCase())
      );
      setFilteredUsers(filtered);
    } else {
      setFilteredUsers(null);
    }
  };

  return (
    <div>
      <div className="flex sm:flex-row flex-col justify-between gap-2">
        <div className="gap-2 inline-flex items-center">
          <p className="capitalize text-3xl font-semibold tracking-tight inline">
            {t("user_administration")}
          </p>
        </div>

        <div className="flex items-center relative justify-between gap-2">
          <div>
            <label
              htmlFor="search-box"
              className="inline-flex items-center w-fit absolute left-1 pointer-events-none rounded-md p-1 text-primary"
            >
              <i className="bi-search"></i>
            </label>

            <input
              id="search-box"
              type="text"
              placeholder={t("search_users")}
              value={searchQuery}
              onChange={(e) => handleSearch(e.target.value)}
              className="border border-neutral-content bg-base-200 focus:border-primary py-1 rounded-md pl-9 pr-2 w-full max-w-[15rem] md:w-[15rem] md:max-w-full duration-200 outline-none"
            />
          </div>

          <Button
            onClick={() => setNewUserModal(true)}
            variant="primary"
            size="icon"
            className="flex items-center px-2 aspect-square relative"
          >
            <i className="bi-plus text-3xl absolute"></i>
          </Button>
        </div>
      </div>

      <Separator className="my-3" />

      {searchQuery && filteredUsers && filteredUsers.length > 0 ? (
        <UserListing
          users={filteredUsers}
          deleteUserModal={deleteUserModal}
          setDeleteUserModal={setDeleteUserModal}
          t={t}
        />
      ) : searchQuery ? (
        <p>{t("no_user_found_in_search")}</p>
      ) : users && users.length > 0 ? (
        <UserListing
          users={users}
          deleteUserModal={deleteUserModal}
          setDeleteUserModal={setDeleteUserModal}
          t={t}
        />
      ) : (
        <p>{t("no_users_found")}</p>
      )}

      {newUserModal && <NewUserModal onClose={() => setNewUserModal(false)} />}
    </div>
  );
}
