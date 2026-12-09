#define _GNU_SOURCE
#include <dlfcn.h>
#include <errno.h>
#include <fcntl.h>
#include <limits.h>
#include <pthread.h>
#include <stdint.h>
#include <stdio.h>
#include <string.h>
#include <sys/stat.h>
#include <unistd.h>

/* LibreOffice 25.8's exported osl_copyFile uses this public RTL string ABI. */
struct rtl_ustring {
    int32_t refs;
    int32_t length;
    uint16_t buffer[];
};

static pthread_mutex_t alias_lock = PTHREAD_MUTEX_INITIALIZER;
static char alias_path[PATH_MAX];
static const char input_path[] = "/proc/self/fd/3";

static int sealed_input(void) {
    struct stat st;
    int flags = fcntl(3, F_GETFL);
    int seals = fcntl(3, F_GET_SEALS);
    const int required = F_SEAL_WRITE | F_SEAL_GROW | F_SEAL_SHRINK | F_SEAL_SEAL;
    return flags >= 0 && (flags & O_ACCMODE) == O_RDONLY && seals == required &&
           fstat(3, &st) == 0 && S_ISREG(st.st_mode) && st.st_nlink == 0 && st.st_uid == geteuid();
}

static int input_alias(const char *path) {
    char process_path[64];
    int n = snprintf(process_path, sizeof(process_path), "/proc/%ld/fd/3", (long)getpid());
    return path && n > 0 && (size_t)n < sizeof(process_path) &&
           (!strcmp(path, input_path) || !strcmp(path, process_path)) && sealed_input();
}

static int copied_alias(const char *path) {
    int match = 0;
    pthread_mutex_lock(&alias_lock);
    if (path && alias_path[0] && !strcmp(path, alias_path) && sealed_input()) {
        char target[sizeof(input_path)];
        ssize_t (*native_readlink)(const char *, char *, size_t) = dlsym(RTLD_NEXT, "readlink");
        if (native_readlink) {
            ssize_t n = native_readlink(path, target, sizeof(target));
            match = n == (ssize_t)(sizeof(input_path) - 1) && !memcmp(target, input_path, sizeof(input_path) - 1);
        }
    }
    pthread_mutex_unlock(&alias_lock);
    return match;
}

ssize_t readlink(const char *path, char *buf, size_t size) {
    if (input_alias(path) || copied_alias(path)) { errno = EINVAL; return -1; }
    ssize_t (*native)(const char *, char *, size_t) = dlsym(RTLD_NEXT, "readlink");
    if (!native) { errno = ENOSYS; return -1; }
    return native(path, buf, size);
}

ssize_t readlinkat(int dirfd, const char *path, char *buf, size_t size) {
    if (path[0] == '/' && (input_alias(path) || copied_alias(path))) { errno = EINVAL; return -1; }
    ssize_t (*native)(int, const char *, char *, size_t) = dlsym(RTLD_NEXT, "readlinkat");
    if (!native) { errno = ENOSYS; return -1; }
    return native(dirfd, path, buf, size);
}

int lstat(const char *path, struct stat *st) {
    if (input_alias(path) || copied_alias(path)) return fstat(3, st);
    int (*native)(const char *, struct stat *) = dlsym(RTLD_NEXT, "lstat");
    if (!native) { errno = ENOSYS; return -1; }
    return native(path, st);
}

static int ascii_url(const struct rtl_ustring *url, char *out, size_t capacity) {
    if (!url || url->length < 0 || (size_t)url->length >= capacity) return 0;
    for (int32_t i = 0; i < url->length; ++i) {
        if (url->buffer[i] < '!' || url->buffer[i] > '~' || url->buffer[i] == '%') return 0;
        out[i] = (char)url->buffer[i];
    }
    out[url->length] = '\0';
    return 1;
}

static int temp_name(const char *name) {
    size_t len = strlen(name);
    if (len < 7 || strncmp(name, "lu", 2) || strcmp(name + len - 4, ".tmp")) return 0;
    for (size_t i = 2; i < len - 4; ++i) {
        char c = name[i];
        if (!((c >= '0' && c <= '9') || (c >= 'a' && c <= 'z') ||
              (c >= 'A' && c <= 'Z') || c == '-' || c == '{' || c == '}')) return 0;
    }
    return 1;
}

static int private_dir(int fd) {
    struct stat st;
    return fstat(fd, &st) == 0 && S_ISDIR(st.st_mode) && st.st_uid == geteuid() && (st.st_mode & 0777) == 0700;
}

static int install_alias(const char *destination) {
    char cwd[PATH_MAX];
    const char prefix[] = "/dev/shm/xirang-asset-jobs/job-";
    if (!getcwd(cwd, sizeof(cwd)) || strncmp(cwd, prefix, sizeof(prefix) - 1)) return 0;
    size_t len = strlen(cwd);
    if (strlen(destination) <= len || strncmp(destination, cwd, len) || strncmp(destination + len, "/home/", 6)) return 0;
    const char *parent = destination + len + 6;
    const char *slash = strchr(parent, '/');
    if (!slash || strchr(slash + 1, '/')) return 0;
    size_t parent_len = (size_t)(slash - parent);
    char parent_name[NAME_MAX + 1];
    if (!parent_len || parent_len > NAME_MAX) return 0;
    memcpy(parent_name, parent, parent_len); parent_name[parent_len] = '\0';
    const char *leaf = slash + 1;
    if (!temp_name(parent_name) || !temp_name(leaf)) return 0;
    int work = open(".", O_PATH | O_DIRECTORY | O_CLOEXEC);
    if (work < 0) return 0;
    int home = openat(work, "home", O_PATH | O_DIRECTORY | O_NOFOLLOW | O_CLOEXEC);
    int dir = home < 0 ? -1 : openat(home, parent_name, O_PATH | O_DIRECTORY | O_NOFOLLOW | O_CLOEXEC);
    int ok = private_dir(work) && home >= 0 && private_dir(home) && dir >= 0 && private_dir(dir) &&
             symlinkat(input_path, dir, leaf) == 0;
    if (dir >= 0) close(dir);
    if (home >= 0) close(home);
    close(work);
    return ok;
}

int osl_copyFile(struct rtl_ustring *from, struct rtl_ustring *to) {
    char source[64], destination_url[PATH_MAX];
    int matched = ascii_url(from, source, sizeof(source)) && !strcmp(source, "file:///proc/self/fd/3");
    if (matched) {
        int ok = 0;
        if (sealed_input() && ascii_url(to, destination_url, sizeof(destination_url)) &&
            !strncmp(destination_url, "file://", 7)) {
            const char *destination = destination_url + 7;
            pthread_mutex_lock(&alias_lock);
            if (!alias_path[0] && install_alias(destination)) {
                memcpy(alias_path, destination, strlen(destination) + 1);
                ok = 1;
            }
            pthread_mutex_unlock(&alias_lock);
        }
        return ok ? 0 : 21;
    }
    int (*native)(struct rtl_ustring *, struct rtl_ustring *) = dlsym(RTLD_NEXT, "osl_copyFile");
    return native ? native(from, to) : 5;
}
