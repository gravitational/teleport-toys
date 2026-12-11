import 'styled-components';
import type { CSSProp } from 'styled-components';
import type { Theme } from 'design/theme';
declare module 'styled-components' { export interface DefaultTheme extends Theme {} }
declare module 'react' { interface Attributes { css?: CSSProp } }
