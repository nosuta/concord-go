// godash:template sha256:d5fa939a59e5560982400c27fa02334089cbe5ab883e988b6768cabaa6cc1776
{{flutter_js}}
{{flutter_build_config}}

_flutter.loader.load({
    onEntrypointLoaded: async function (engineInitializer) {
        const appRunner = await engineInitializer.initializeEngine({
            useColorEmoji: true,
        });
        await appRunner.runApp();
        document.getElementById("loading").remove();
    }
});
